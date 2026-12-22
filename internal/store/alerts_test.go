package store

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/migrations"
)

// TestMigrateStage2 covers the upgrade of a stage 2 database: a probe that is down gets an open incident.
func TestMigrateStage2(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"0001_settings.sql", "0002_results.sql"} {
		b, err := migrations.FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(b)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO probes (id, name, type, target, timeout_ms, fail_threshold, ok_threshold)
			VALUES (1, 'a', 'http', 'http://a', 1000, 3, 1), (2, 'b', 'http', 'http://b', 1000, 3, 1);
		INSERT INTO probe_state (probe_id, status, since) VALUES (1, 'DOWN', 1000), (2, 'UP', 1000);
		PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	down, _, err := st.OpenAlerts(ctx)
	if err != nil || len(down) != 1 || down[0].ProbeID != 1 || down[0].StartedAt.Unix() != 1000 || down[0].NotifiedAt != nil {
		t.Errorf("инциденты после обновления: %+v %v", down, err)
	}
}

// flakyAlerter fails the given number of times, then opens an incident.
type flakyAlerter struct{ fails, calls, committed int }

func (a *flakyAlerter) HandleTransition(ctx context.Context, tx *AlertTx, tr state.Transition) error {
	a.calls++
	if _, err := tx.CreateIncident(ctx, Incident{ProbeID: tr.ProbeID, Kind: IncidentDown, StartedAt: tr.At}); err != nil {
		return err
	}
	if a.calls <= a.fails {
		return errors.New("сбой")
	}
	return nil
}

func (a *flakyAlerter) Committed() { a.committed++ }

// TestTransitionIsAtomic checks that the state and the incident are written together, and on an error the batch is retried.
func TestTransitionIsAtomic(t *testing.T) {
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
	al := &flakyAlerter{fails: 2}
	w := st.NewResultWriter(clock.NewFake(t0), slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.SetAlerter(al)
	var b batch
	b.add(state.Update{State: state.Snapshot{ProbeID: id, Status: state.Down, Since: t0},
		Transition: &state.Transition{ProbeID: id, From: state.Up, To: state.Down, At: t0}})
	for i, want := range []int{0, 0, 1, 1} {
		w.flush(&b)
		saved, err := st.LoadProbeStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		down, _, err := st.OpenAlerts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(saved) != want || len(down) != want || al.committed != want {
			t.Errorf("запись %d: состояний %d, инцидентов %d, подтверждений %d, нужно %d", i+1, len(saved), len(down), al.committed, want)
		}
	}
	if al.calls != 3 {
		t.Errorf("вызовов %d", al.calls)
	}
}
