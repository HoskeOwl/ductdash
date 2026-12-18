// Package store работает с SQLite: миграции и репозитории настроек.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/HoskeOwl/ductdash/migrations"

	_ "modernc.org/sqlite" // драйвер sqlite без CGO
)

// FileName — имя файла базы в каталоге данных.
const FileName = "homewatch.db"

// readPool — размер пула соединений на чтение.
const readPool = 4

// Store — доступ к базе. Запись идёт через одно соединение, чтение — через небольшой пул.
type Store struct {
	path string
	w    *sql.DB
	r    *sql.DB
}

// Open открывает (или создаёт) базу и применяет миграции.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("database directory: %w", err)
	}
	w, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, fmt.Errorf("opening the database: %w", err)
	}
	w.SetMaxOpenConns(1)
	s := &Store{path: path, w: w}
	if err := s.migrate(ctx); err != nil {
		_ = w.Close()
		return nil, err
	}
	r, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("opening the database for reading: %w", err)
	}
	r.SetMaxOpenConns(readPool)
	r.SetMaxIdleConns(readPool)
	s.r = r
	return s, nil
}

func dsn(path string, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	if !readOnly {
		// Только до journal_mode: он создаёт файл, после этого режим меняет лишь VACUUM.
		q.Add("_pragma", "auto_vacuum(INCREMENTAL)")
	}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "cache_size(-2000)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Set("_txlock", "immediate")
	}
	return "file:" + path + "?" + q.Encode()
}

// Close закрывает соединения.
func (s *Store) Close() error {
	return errors.Join(s.r.Close(), s.w.Close())
}

// Ping проверяет, что база отвечает.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	if err := s.r.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("database unavailable: %w", err)
	}
	return nil
}

// migrate применяет миграции с номером больше PRAGMA user_version.
func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.w.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("schema version: %w", err)
	}
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		return fmt.Errorf("listing migrations: %w", err)
	}
	slices.Sort(files)
	for _, f := range files {
		num, _, _ := strings.Cut(f, "_")
		n, err := strconv.Atoi(num)
		if err != nil {
			return fmt.Errorf("migration number %s: %w", f, err)
		}
		if n <= version {
			continue
		}
		body, err := migrations.FS.ReadFile(f)
		if err != nil {
			return fmt.Errorf("migration %s: %w", f, err)
		}
		tx, err := s.w.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("migration %s: %w", f, err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: %w", f, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", n)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: %w", f, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %s: %w", f, err)
		}
		version = n
	}
	return s.enableAutoVacuum(ctx)
}

// enableAutoVacuum один раз перестраивает базу, созданную до этапа 5: в ней auto_vacuum не включился,
// и очистка не уменьшала бы файл.
func (s *Store) enableAutoVacuum(ctx context.Context) error {
	var mode int
	if err := s.w.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err != nil {
		return fmt.Errorf("auto_vacuum: %w", err)
	}
	if mode != 0 {
		return nil
	}
	// Соединение уже просило INCREMENTAL в dsn, VACUUM применяет это к файлу.
	// Неудача не мешает работать: базу мог занять другой процесс или не хватило места на копию.
	if _, err := s.w.ExecContext(ctx, "VACUUM"); err != nil && ctx.Err() != nil {
		return fmt.Errorf("auto_vacuum: %w", err)
	}
	return nil
}
