package backup

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/store"
)

const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"/>`

// newData creates a data directory with one card and its icon. The database stays open, as with a running server.
func newData(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	_, err = st.ApplySettings(context.Background(), func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Sections = []config.Section{{Name: "A", Cards: []config.Card{{Name: "x", URL: "https://x.lan", Icon: "card-1.svg"}}}}
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "icons"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "icons", "card-1.svg"), []byte(svg), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// checkDB opens the copy as a working database and checks the card.
func checkDB(t *testing.T, dir string) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if s, err := st.LoadSnapshot(context.Background()); err != nil || s.CardCount() != 1 {
		t.Fatalf("копия базы: %+v, %v", s, err)
	}
}

func TestToFileZipRestores(t *testing.T) {
	data, outDir := newData(t), t.TempDir()
	out := filepath.Join(outDir, "b.zip")
	if err := ToFile(context.Background(), data, out, time.Unix(1.7e9, 0)); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(out); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("права архива: %v, %v", st.Mode(), err)
	}
	if left, _ := os.ReadDir(outDir); len(left) != 1 {
		t.Errorf("остались временные файлы: %v", left)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	clean := t.TempDir()
	for _, f := range zr.File {
		dst := filepath.Join(clean, f.Name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			t.Fatal(err)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checkDB(t, clean)
	p, _ := icons.NewDir(clean).Path("card-1.svg")
	if b, err := os.ReadFile(p); err != nil || string(b) != svg {
		t.Errorf("иконка после восстановления: %q, %v", b, err)
	}
}

func TestToFileDatabaseOnly(t *testing.T) {
	data, clean := newData(t), t.TempDir()
	if err := ToFile(context.Background(), data, filepath.Join(clean, store.FileName), time.Now()); err != nil {
		t.Fatal(err)
	}
	checkDB(t, clean)
}

func TestToFileRefuses(t *testing.T) {
	data, dir := newData(t), t.TempDir()
	taken := filepath.Join(dir, "taken.zip")
	if err := os.WriteFile(taken, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ToFile(context.Background(), data, taken, time.Now()); err == nil {
		t.Error("существующий файл перезаписан")
	}
	if b, _ := os.ReadFile(taken); string(b) != "old" {
		t.Errorf("существующий файл изменён: %q", b)
	}
	// A typo in the data directory does not create an empty database and an empty backup.
	out := filepath.Join(dir, "new.zip")
	if err := ToFile(context.Background(), filepath.Join(dir, "nodata"), out, time.Now()); err == nil {
		t.Error("нет базы, а копия сделана")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("остался файл %s: %v", out, err)
	}
	// An interrupted copy does not leave an unfinished file.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ToFile(ctx, data, out, time.Now()); err == nil {
		t.Error("отменённая копия прошла")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("остался файл %s: %v", out, err)
	}
}
