package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"
)

// Event delivery outcomes for the log on /admin.
const (
	DeliverySent     = "sent"     // the channel accepted the message
	DeliveryQueued   = "queued"   // waiting in the queue
	DeliveryDeferred = "deferred" // waiting for the digest at the end of quiet hours
	DeliveryFailed   = "failed"   // not delivered within a day
)

// RecentNotification is a row of the notification log.
type RecentNotification struct {
	At       time.Time
	Kind     string // down, up, degraded
	Probe    string
	Channel  string
	Incident Incident
	Result   string
}

// RecentNotifications returns the latest events, newest first. Events that were not sent
// because the same channel got them through another group are skipped.
func (s *Store) RecentNotifications(ctx context.Context, limit int) ([]RecentNotification, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT n.created_at, n.kind, p.name, c.name, n.sent_at, n.deferred_until,
			EXISTS (SELECT 1 FROM outbox o WHERE o.id = n.outbox_id), i.id, i.probe_id, i.kind, i.started_at, i.ended_at, i.cause
		FROM notifications n
		JOIN incidents i ON i.id = n.incident_id
		JOIN probes p ON p.id = i.probe_id
		JOIN notify_channels c ON c.id = n.channel_id
		WHERE n.outbox_id IS NOT NULL OR n.deferred_until IS NOT NULL
		ORDER BY n.created_at DESC, n.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("reading the notification log: %w", err)
	}
	var out []RecentNotification
	if err := scanAll(rows, func() error {
		var (
			r                     RecentNotification
			created, started      int64
			sent, deferred, ended sql.NullInt64
			queued                bool
		)
		if err := rows.Scan(&created, &r.Kind, &r.Probe, &r.Channel, &sent, &deferred, &queued,
			&r.Incident.ID, &r.Incident.ProbeID, &r.Incident.Kind, &started, &ended, &r.Incident.Cause); err != nil {
			return err
		}
		r.At, r.Incident.StartedAt, r.Incident.EndedAt = unix(created), unix(started), unixPtr(ended)
		switch {
		case sent.Valid:
			r.Result = DeliverySent
		case deferred.Valid:
			r.Result = DeliveryDeferred
		case queued:
			r.Result = DeliveryQueued
		default:
			r.Result = DeliveryFailed
		}
		out = append(out, r)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading the notification log: %w", err)
	}
	return out, nil
}

// ClearChannelFailure clears a channel failure: it accepted a message. The channel queue is retried right away.
func (s *Store) ClearChannelFailure(ctx context.Context, channelID int64, now time.Time) error {
	return s.outboxTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM channel_failures WHERE channel_id = ?", channelID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE outbox SET next_at = min(next_at, ?) WHERE channel_id = ?", now.Unix(), channelID)
		return err
	})
}

// Cutoffs are the retention boundaries: older rows are deleted. Zero time means do not touch.
type Cutoffs struct {
	Results   time.Time
	Hourly    time.Time
	Incidents time.Time
}

// Counts is how many rows are deleted: checks, hourly rollups, closed incidents.
type Counts struct{ Results, Hourly, Incidents int64 }

const (
	// purgeChunk is how many rows are deleted in a single transaction, so as not to hold up writes for long.
	purgeChunk = 10000
	// vacuumChunk is how many pages are returned to the file system in a single transaction.
	vacuumChunk = 2000
)

// CountOlder counts the rows that Purge will delete.
func (s *Store) CountOlder(ctx context.Context, c Cutoffs) (n Counts, err error) {
	for _, q := range []struct {
		before time.Time
		query  string
		n      *int64
	}{
		{c.Results, "SELECT count(*) FROM results WHERE ts < ?", &n.Results},
		{c.Hourly, "SELECT count(*) FROM results_hourly WHERE hour < ?", &n.Hourly},
		{c.Incidents, "SELECT count(*) FROM incidents WHERE ended_at < ?", &n.Incidents},
	} {
		if q.before.IsZero() {
			continue
		}
		if err := s.r.QueryRowContext(ctx, q.query, q.before.Unix()).Scan(q.n); err != nil {
			return Counts{}, fmt.Errorf("counting old data: %w", err)
		}
	}
	return n, nil
}

// Purge deletes old rows in chunks: check results get written in between.
// An incident is deleted together with its notification history. Open incidents are not deleted.
func (s *Store) Purge(ctx context.Context, c Cutoffs) (n Counts, err error) {
	del := func(total *int64, q string, args ...any) error {
		for {
			res, err := s.w.ExecContext(ctx, q, append(args, purgeChunk)...)
			if err != nil {
				return err
			}
			k, err := res.RowsAffected()
			*total += k
			if err != nil || k < purgeChunk {
				return err
			}
		}
	}
	// The table key starts with probe_id, so we delete probe by probe: this way the query uses the key.
	ids, err := s.probeIDs(ctx)
	if err != nil {
		return n, fmt.Errorf("cleanup: %w", err)
	}
	for _, id := range ids {
		if !c.Results.IsZero() {
			if err := del(&n.Results, `DELETE FROM results WHERE probe_id = ? AND ts IN
				(SELECT ts FROM results WHERE probe_id = ? AND ts < ? ORDER BY ts LIMIT ?)`, id, id, c.Results.Unix()); err != nil {
				return n, fmt.Errorf("cleaning up checks: %w", err)
			}
		}
		if !c.Hourly.IsZero() {
			if err := del(&n.Hourly, `DELETE FROM results_hourly WHERE probe_id = ? AND hour IN
				(SELECT hour FROM results_hourly WHERE probe_id = ? AND hour < ? ORDER BY hour LIMIT ?)`, id, id, c.Hourly.Unix()); err != nil {
				return n, fmt.Errorf("cleaning up summaries: %w", err)
			}
		}
	}
	if !c.Incidents.IsZero() {
		if err := del(&n.Incidents, "DELETE FROM incidents WHERE id IN (SELECT id FROM incidents WHERE ended_at < ? LIMIT ?)", c.Incidents.Unix()); err != nil {
			return n, fmt.Errorf("cleaning up incidents: %w", err)
		}
	}
	if err := s.vacuum(ctx); err != nil {
		return n, fmt.Errorf("freeing space: %w", err)
	}
	return n, nil
}

// vacuum returns free pages to the file system, also in chunks.
func (s *Store) vacuum(ctx context.Context) error {
	free := func() (n int64, err error) {
		err = s.w.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&n)
		return n, err
	}
	n, err := free()
	for err == nil && n > 0 {
		if _, err = s.w.ExecContext(ctx, fmt.Sprintf("PRAGMA incremental_vacuum(%d)", vacuumChunk)); err != nil {
			break
		}
		was := n
		if n, err = free(); n >= was {
			break // a database without auto_vacuum
		}
	}
	return err
}

// Size returns the size of the database on disk including the WAL.
func (s *Store) Size() int64 {
	var n int64
	for _, suffix := range []string{"", "-wal"} {
		if st, err := os.Stat(s.path + suffix); err == nil {
			n += st.Size()
		}
	}
	return n
}

// Backup writes a consistent copy of the database to a new file without stopping writes.
func (s *Store) Backup(ctx context.Context, dst string) error { return BackupFile(ctx, s.path, dst) }

// BackupFile copies the src database without applying migrations to it: a server of another version may have it open.
func BackupFile(ctx context.Context, src, dst string) error {
	// A separate connection: the read pool is opened with query_only, and copying would occupy
	// the only write connection for a long time.
	db, err := sql.Open("sqlite", dsn(src, false))
	if err != nil {
		return fmt.Errorf("database copy: %w", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("database copy: %w", err)
	}
	return nil
}
