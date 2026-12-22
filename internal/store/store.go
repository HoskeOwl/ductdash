// Package store works with SQLite: migrations and settings repositories.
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

	_ "modernc.org/sqlite" // sqlite driver without CGO
)

// FileName is the database file name in the data directory.
const FileName = "ductdash.db"

// readPool is the size of the read connection pool.
const readPool = 4

// Store provides access to the database. Writes go through one connection, reads through a small pool.
type Store struct {
	path string
	w    *sql.DB
	r    *sql.DB
}

// Open opens (or creates) the database and applies migrations.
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
		// Only before journal_mode: it creates the file, and after that only VACUUM changes the mode.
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

// Close closes the connections.
func (s *Store) Close() error {
	return errors.Join(s.r.Close(), s.w.Close())
}

// Ping checks that the database responds.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	if err := s.r.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return fmt.Errorf("database unavailable: %w", err)
	}
	return nil
}

// migrate applies the migrations numbered higher than PRAGMA user_version.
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

// enableAutoVacuum rebuilds, once, a database created before stage 5: auto_vacuum did not turn on in it,
// and cleanup would not shrink the file.
func (s *Store) enableAutoVacuum(ctx context.Context) error {
	var mode int
	if err := s.w.QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err != nil {
		return fmt.Errorf("auto_vacuum: %w", err)
	}
	if mode != 0 {
		return nil
	}
	// The connection already requested INCREMENTAL in the dsn, VACUUM applies it to the file.
	// A failure does not get in the way: another process may hold the database, or there was no room for a copy.
	if _, err := s.w.ExecContext(ctx, "VACUUM"); err != nil && ctx.Err() != nil {
		return fmt.Errorf("auto_vacuum: %w", err)
	}
	return nil
}
