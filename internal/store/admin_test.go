package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

// TestPurge — удаляются только строки старше границы, открытый инцидент остаётся.
func TestPurge(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Probes = probeFixture("a")
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := st.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := snap.Probes[0].ID
	var ups []state.Update
	for d := range 10 {
		r := probe.Result{ProbeID: id, At: t0.AddDate(0, 0, -d), OK: true}
		ups = append(ups, state.Update{State: state.Snapshot{ProbeID: id, Status: state.Up, Since: t0}, Result: &r})
	}
	runWriter(t, st, ups)
	for _, q := range []string{
		"INSERT INTO incidents (probe_id, kind, started_at, ended_at, cause) VALUES (?, 'down', 100, 200, '')",
		"INSERT INTO incidents (probe_id, kind, started_at, cause) VALUES (?, 'down', 300, '')",
	} {
		if _, err := st.w.ExecContext(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	cut := Cutoffs{Results: t0.AddDate(0, 0, -4).Add(-time.Hour), Incidents: t0}
	res, inc, err := st.CountOlder(ctx, cut)
	if err != nil || res != 5 || inc != 1 {
		t.Fatalf("к удалению %d проверок, %d инцидентов, %v", res, inc, err)
	}
	if err := st.Purge(ctx, cut); err != nil {
		t.Fatal(err)
	}
	if res, inc, err = st.CountOlder(ctx, Cutoffs{Results: t0.Add(time.Hour), Incidents: t0}); err != nil || res != 5 || inc != 0 {
		t.Errorf("осталось %d проверок, %d закрытых инцидентов, %v", res, inc, err)
	}
	var open int
	if err := st.r.QueryRowContext(ctx, "SELECT count(*) FROM incidents").Scan(&open); err != nil || open != 1 {
		t.Errorf("открытых инцидентов %d, %v", open, err)
	}
}
