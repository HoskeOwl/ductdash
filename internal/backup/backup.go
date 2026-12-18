// Package backup собирает копию данных сервиса: базу и свои иконки карточек.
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

// WriteZip пишет архив из готовой копии базы и каталога icons/.
// Архив распаковывается прямо в пустой каталог данных.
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
		// Иконку могли удалить, пока копировалась база.
		if err := add("icons/"+n, p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return zw.Close()
}

// ToFile снимает копию с каталога данных работающего или остановленного сервиса в новый файл out:
// *.zip — база вместе с иконками, любое другое имя — только база. Готовый файл не перезаписывается,
// недописанный удаляется. В базе бывают токены каналов, поэтому читать файл может только владелец.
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
		// VACUUM INTO принимает существующий файл, если он пуст.
		return store.BackupFile(ctx, src, out)
	}
	// Временная копия лежит рядом с архивом: там точно можно писать и ждут файл такого размера.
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
