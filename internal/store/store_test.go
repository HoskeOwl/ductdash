package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/HoskeOwl/ductdash/internal/config"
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

	// Повторное открытие не применяет миграции заново и видит данные.
	st, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var version int
	if err := st.r.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 3 {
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
