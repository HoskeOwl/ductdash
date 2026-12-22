package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/migrations"
)

func TestOpenMigratesAndReopens(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sub", FileName)
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	empty, err := st.IsEmpty(ctx)
	if err != nil || !empty {
		t.Fatalf("IsEmpty = %v, %v", empty, err)
	}
	_, err = st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Settings.Title = "Дом"
		cur.Settings.Theme = config.ThemeDark
		cur.Sections = []config.Section{{Name: "A", Cards: []config.Card{{Name: "x", URL: "https://x.lan"}}}}
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	// Reopening does not apply migrations again and sees the data.
	st, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var version int
	if err := st.r.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 5 {
		t.Fatalf("user_version = %d, %v", version, err)
	}
	var mode string
	if err := st.r.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v", mode, err)
	}
	snap, err := st.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Rev != 1 || snap.Settings.Title != "Дом" || snap.Settings.Theme != "dark" || snap.CardCount() != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestApplySettingsRollsBackOnInvalid(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, err = st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Sections = []config.Section{{Name: "A", Cards: []config.Card{{Name: "x", URL: "nope"}}}}
		return cur, nil
	})
	if err == nil {
		t.Fatal("ожидалась ошибка проверки")
	}
	if empty, _ := st.IsEmpty(ctx); !empty {
		t.Fatal("неверные настройки записались")
	}
}

func TestReaderIsReadOnly(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.r.ExecContext(ctx, "INSERT INTO settings (key, value) VALUES ('a', 'b')"); err == nil {
		t.Fatal("пул чтения принял запись")
	}
}

// TestMigrateProbeBlocks checks that a database of the previous version gets blocks, while the probes, their history and groups stay.
func TestMigrateProbeBlocks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	db, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, f := range []string{"0001_settings.sql", "0002_results.sql", "0003_alerts.sql", "0004_stats.sql"} {
		b, err := migrations.FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO probes (id, name, type, target, timeout_ms, fail_threshold, ok_threshold) VALUES
			(1, 'nas', 'http', 'http://nas.lan', 5000, 3, 1), (2, 'Router', 'http', 'http://r.lan', 5000, 3, 1), (3, 'Cloud', 'http', 'http://c.lan', 5000, 3, 1);
		INSERT INTO notify_groups (id, name, events) VALUES (1, 'home', 'down');
		INSERT INTO probe_notify_groups (probe_id, group_id) VALUES (2, 1);
		INSERT INTO results (probe_id, ts, ok, latency_ms) VALUES (1, 100, 1, 5), (2, 100, 1, 5);
		PRAGMA user_version = 4`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	load := func() (*config.Snapshot, string) {
		t.Helper()
		s, err := st.LoadSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range s.Probes {
			out = append(out, p.Block+"/"+p.Name)
		}
		return s, strings.Join(out, " ")
	}
	s, got := load()
	if got != "/Cloud /nas /Router" || len(s.Blocks) != 0 || len(s.Probes[2].Notify) != 1 {
		t.Fatalf("после миграции: %s, %+v", got, s)
	}

	// The order of blocks and probes is kept, probe ids do not change.
	if _, err := st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Blocks = []config.Block{{Name: "Z"}, {Name: "A"}}
		cur.Probes[0].Block, cur.Probes[2].Block = "A", "Z"
		cur.Probes[0], cur.Probes[2] = cur.Probes[2], cur.Probes[0]
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	s, got = load()
	if got != "Z/Router /nas A/Cloud" || s.Blocks[0].Name != "Z" || s.Probes[0].ID != 2 {
		t.Fatalf("после перестановки: %s, %+v", got, s.Blocks)
	}
	// A deleted block does not take the probe with it.
	if _, err := st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Blocks, cur.Probes[0].Block = cur.Blocks[1:], ""
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, got = load(); got != "/Router /nas A/Cloud" {
		t.Errorf("после удаления блока: %s", got)
	}
	var n int
	if err := st.r.QueryRowContext(ctx, "SELECT count(*) FROM results").Scan(&n); err != nil || n != 2 {
		t.Errorf("проверок осталось %d, %v", n, err)
	}
}
