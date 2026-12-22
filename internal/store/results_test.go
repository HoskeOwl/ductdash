package store

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

var t0 = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

func probeFixture(names ...string) []config.Probe {
	var out []config.Probe
	for _, n := range names {
		out = append(out, config.Probe{Name: n, Type: config.ProbeHTTP, Target: "http://" + n + ".lan",
			TimeoutMS: 1000, FailThreshold: 3, OKThreshold: 1, HTTP: &config.HTTPSpec{}})
	}
	return out
}

// runWriter passes updates through ResultWriter and waits until the rest is written on stop.
func runWriter(t *testing.T, st *Store, updates []state.Update) {
	t.Helper()
	w := st.NewResultWriter(clock.NewFake(t0), slog.New(slog.NewTextHandler(testWriter{t}, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	for _, u := range updates {
		w.Save(u)
	}
	cancel()
	<-done
	w.Save(state.Update{}) // after the stop Save does not block
}

// TestStatesSurviveRestart checks that a state recorded by the writer is read after the database is reopened,
// and the tracker restores the statuses from it.
func TestStatesSurviveRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Probes = probeFixture("down", "up", "removed")
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := st.LoadSnapshot(ctx) // the database assigns the ids of new probes
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, p := range snap.Probes {
		ids[p.Name] = p.ID
	}
	lat := 38 * time.Millisecond
	cert := t0.Add(60 * 24 * time.Hour)
	fail := probe.Result{ProbeID: ids["down"], At: t0, Latency: 5 * time.Second, Code: "", Err: "таймаут"}
	ok := probe.Result{ProbeID: ids["up"], At: t0, OK: true, Latency: lat, Code: "200", CertUntil: &cert}
	downState := state.Snapshot{ProbeID: ids["down"], Status: state.Down, Since: t0, FailStreak: 3}
	upState := state.Snapshot{ProbeID: ids["up"], Status: state.Up, Since: t0.Add(-time.Hour), OKStreak: 7, LastLatency: &lat, CertUntil: &cert}
	runWriter(t, st, []state.Update{
		{State: downState, Result: &fail, Transition: &state.Transition{ProbeID: ids["down"], From: state.Up, To: state.Down, At: t0}},
		{State: upState, Result: &ok},
	})

	// The probe was deleted from the settings while the result was waiting to be written: the batch is still written.
	if _, err := st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Probes = slices.DeleteFunc(cur.Probes, func(p config.Probe) bool { return p.Name == "removed" })
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	gone := probe.Result{ProbeID: ids["removed"], At: t0.Add(time.Minute), OK: true}
	late := probe.Result{ProbeID: ids["up"], At: t0.Add(time.Minute), OK: true, Latency: lat, Code: "200"}
	runWriter(t, st, []state.Update{
		{State: state.Snapshot{ProbeID: ids["removed"], Status: state.Up, Since: t0}, Result: &gone},
		{State: upState, Result: &late},
	})
	var n int
	if err := st.r.QueryRowContext(ctx, "SELECT count(*) FROM results").Scan(&n); err != nil || n != 3 {
		t.Fatalf("строк results = %d, %v", n, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	saved, err := st.LoadProbeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 {
		t.Fatalf("состояний %d: %+v", len(saved), saved)
	}
	snap2, err := st.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tr := state.NewTracker(slog.New(slog.NewTextHandler(io.Discard, nil)))
	tr.Init(snap2.Probes, saved, t0.Add(2*time.Hour))
	tests := []struct {
		name  string
		want  state.Snapshot
		since time.Time
	}{
		{"down", downState, t0},
		{"up", upState, t0.Add(-time.Hour)},
	}
	for _, tt := range tests {
		v, ok := tr.Get(ids[tt.name])
		if !ok || v.Status != tt.want.Status || !v.Since.Equal(tt.since) || v.FailStreak != tt.want.FailStreak ||
			v.OKStreak != tt.want.OKStreak || (v.LastLatency == nil) != (tt.want.LastLatency == nil) {
			t.Errorf("%s после рестарта: %+v", tt.name, v)
		}
		if tt.want.CertUntil != nil && (v.CertUntil == nil || !v.CertUntil.Equal(*tt.want.CertUntil)) {
			t.Errorf("%s: срок сертификата %v", tt.name, v.CertUntil)
		}
	}
	if tr.Attention() != 1 {
		t.Errorf("счётчик после рестарта %d", tr.Attention())
	}
}

// testWriter sends the writer's log to the test log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(p))
	return len(p), nil
}
