// Package backup makes a copy of the service data: the database and custom card icons.
package backup

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// WriteZip writes an archive from a ready database copy and the icons/ directory.
// The archive unpacks straight into an empty data directory.
func WriteZip(w io.Writer, dbCopy string, dir icons.Dir, now time.Time) error {
	names, err := dir.Files()
	if err != nil {
		return err
	}
	zw := zip.NewWriter(w)
	add := func(name, path string) error {
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now})
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		return err
	}
	if err := add(store.FileName, dbCopy); err != nil {
		return err
	}
	for _, n := range names {
		p, ok := dir.Path(n)
		if !ok {
			continue
		}
		// The icon may have been deleted while the database was being copied.
		if err := add("icons/"+n, p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return zw.Close()
}

// ToFile copies the data directory of a running or stopped service to a new file out:
// *.zip is the database with the icons, any other name is the database only. An existing file is not
// overwritten, an unfinished one is deleted. The database may contain channel tokens, so only the owner can read the file.
func ToFile(ctx context.Context, dataDir, out string, now time.Time) (err error) {
	src := filepath.Join(dataDir, store.FileName)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("source database: %w", err)
	}
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("backup file: %w", err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("backup file: %w", cerr)
		}
		if err != nil {
			_ = os.Remove(out)
		}
	}()
	if !strings.EqualFold(filepath.Ext(out), ".zip") {
		// VACUUM INTO accepts an existing file if it is empty.
		return store.BackupFile(ctx, src, out)
	}
	// The temporary copy sits next to the archive: that place is writable and a file of this size is expected there.
	tmp, err := os.MkdirTemp(filepath.Dir(out), "ductdash-backup-")
	if err != nil {
		return fmt.Errorf("temporary directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	dbCopy := filepath.Join(tmp, store.FileName)
	if err := store.BackupFile(ctx, src, dbCopy); err != nil {
		return err
	}
	if err := WriteZip(f, dbCopy, icons.NewDir(dataDir), now); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	return nil
}
