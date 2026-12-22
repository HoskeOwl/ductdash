package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/HoskeOwl/ductdash/internal/notify"
)

var _ notify.Queue = (*Store)(nil)

// Heads returns the first message of each channel.
func (s *Store) Heads(ctx context.Context) ([]notify.Item, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT o.id, o.channel_id, c.name, c.url, o.group_id, o.payload, o.created_at, o.attempts, o.next_at
		FROM outbox o JOIN notify_channels c ON c.id = o.channel_id
		WHERE o.id IN (SELECT min(id) FROM outbox GROUP BY channel_id) ORDER BY o.id`)
	if err != nil {
		return nil, fmt.Errorf("reading outbox: %w", err)
	}
	var out []notify.Item
	if err := scanAll(rows, func() error {
		var (
			it            notify.Item
			group         sql.NullInt64
			payload       string
			created, next int64
		)
		if err := rows.Scan(&it.ID, &it.ChannelID, &it.ChannelName, &it.ChannelURL, &group, &payload, &created, &it.Attempts, &next); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(payload), &it.Message); err != nil {
			return fmt.Errorf("message %d: %w", it.ID, err)
		}
		it.GroupID, it.CreatedAt, it.NextAt = group.Int64, unix(created), unix(next)
		out = append(out, it)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading outbox: %w", err)
	}
	return out, nil
}

// Delivered deletes the message, records the send time of its events and clears the channel failure.
func (s *Store) Delivered(ctx context.Context, it notify.Item, at time.Time) error {
	return s.outboxTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE notifications SET sent_at = ? WHERE outbox_id = ?", at.Unix(), it.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM outbox WHERE id = ?", it.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM channel_failures WHERE channel_id = ?", it.ChannelID)
		return err
	})
}

// Failed records a failed attempt.
func (s *Store) Failed(ctx context.Context, it notify.Item, at, next time.Time, reason string) error {
	return s.outboxTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE outbox SET attempts = attempts + 1, next_at = ?, last_error = ? WHERE id = ?",
			next.Unix(), reason, it.ID); err != nil {
			return err
		}
		return markFailure(ctx, tx, it.ChannelID, at, reason, 0)
	})
}

// Expired deletes a message that was not delivered within a day.
func (s *Store) Expired(ctx context.Context, it notify.Item, at time.Time, reason string) error {
	return s.outboxTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM outbox WHERE id = ?", it.ID); err != nil {
			return err
		}
		return markFailure(ctx, tx, it.ChannelID, at, reason, 1)
	})
}

func markFailure(ctx context.Context, tx *sql.Tx, channelID int64, at time.Time, reason string, dropped int) error {
	// The channel may have been deleted while the send was in progress.
	_, err := tx.ExecContext(ctx, `INSERT INTO channel_failures (channel_id, since, last_error, dropped)
		SELECT ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM notify_channels WHERE id = ?)
		ON CONFLICT (channel_id) DO UPDATE SET last_error = excluded.last_error, dropped = dropped + excluded.dropped`,
		channelID, at.Unix(), reason, dropped, channelID)
	return err
}

func (s *Store) outboxTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("outbox: starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return fmt.Errorf("outbox: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("outbox: commit: %w", err)
	}
	return nil
}
