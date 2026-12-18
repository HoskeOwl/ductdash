package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"
)

// Итоги отправки события для журнала на /admin.
const (
	DeliverySent     = "sent"     // канал принял сообщение
	DeliveryQueued   = "queued"   // ждёт в очереди
	DeliveryDeferred = "deferred" // ждёт сводки в конце тихих часов
	DeliveryFailed   = "failed"   // за сутки не доставлено
)

// RecentNotification — строка журнала уведомлений.
type RecentNotification struct {
	At       time.Time
	Kind     string // down, up, degraded
	Probe    string
	Channel  string
	Incident Incident
	Result   string
}

// RecentNotifications возвращает последние события, новые сверху. События, которые не отправлялись,
// потому что тот же канал получил их через другую группу, пропускаются.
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
		return nil, fmt.Errorf("чтение журнала уведомлений: %w", err)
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
		return nil, fmt.Errorf("чтение журнала уведомлений: %w", err)
	}
	return out, nil
}

// ClearChannelFailure снимает сбой канала: он принял сообщение. Очередь канала повторяется сразу.
func (s *Store) ClearChannelFailure(ctx context.Context, channelID int64, now time.Time) error {
	return s.outboxTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM channel_failures WHERE channel_id = ?", channelID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE outbox SET next_at = min(next_at, ?) WHERE channel_id = ?", now.Unix(), channelID)
		return err
	})
}

// Cutoffs — границы хранения: более старые строки удаляются. Нулевое время — не трогать.
type Cutoffs struct {
	Results   time.Time
	Incidents time.Time
}

// purgeChunk — сколько строк удаляется за одну транзакцию, чтобы не держать запись надолго.
const purgeChunk = 10000

// CountOlder считает строки, которые удалит Purge: проверки и закрытые инциденты.
func (s *Store) CountOlder(ctx context.Context, c Cutoffs) (results, incidents int64, err error) {
	if !c.Results.IsZero() {
		if err := s.r.QueryRowContext(ctx, "SELECT count(*) FROM results WHERE ts < ?", c.Results.Unix()).Scan(&results); err != nil {
			return 0, 0, fmt.Errorf("подсчёт старых проверок: %w", err)
		}
	}
	if !c.Incidents.IsZero() {
		if err := s.r.QueryRowContext(ctx, "SELECT count(*) FROM incidents WHERE ended_at < ?", c.Incidents.Unix()).Scan(&incidents); err != nil {
			return 0, 0, fmt.Errorf("подсчёт старых инцидентов: %w", err)
		}
	}
	return results, incidents, nil
}

// Purge удаляет старые строки порциями. Вместе с инцидентом удаляется история его уведомлений.
// Открытые инциденты не удаляются.
func (s *Store) Purge(ctx context.Context, c Cutoffs) error {
	del := func(q string, args ...any) error {
		for {
			res, err := s.w.ExecContext(ctx, q, append(args, purgeChunk)...)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n < purgeChunk {
				return err
			}
		}
	}
	if !c.Results.IsZero() {
		// Ключ таблицы — (probe_id, ts), поэтому удаляем по пробам: так запрос идёт по ключу.
		rows, err := s.r.QueryContext(ctx, "SELECT id FROM probes")
		if err != nil {
			return fmt.Errorf("очистка проверок: %w", err)
		}
		var ids []int64
		if err := scanAll(rows, func() error {
			var id int64
			err := rows.Scan(&id)
			ids = append(ids, id)
			return err
		}); err != nil {
			return fmt.Errorf("очистка проверок: %w", err)
		}
		for _, id := range ids {
			if err := del(`DELETE FROM results WHERE probe_id = ? AND ts IN
				(SELECT ts FROM results WHERE probe_id = ? AND ts < ? ORDER BY ts LIMIT ?)`, id, id, c.Results.Unix()); err != nil {
				return fmt.Errorf("очистка проверок: %w", err)
			}
		}
	}
	if !c.Incidents.IsZero() {
		if err := del("DELETE FROM incidents WHERE id IN (SELECT id FROM incidents WHERE ended_at < ? LIMIT ?)", c.Incidents.Unix()); err != nil {
			return fmt.Errorf("очистка инцидентов: %w", err)
		}
	}
	if _, err := s.w.ExecContext(ctx, "PRAGMA incremental_vacuum"); err != nil {
		return fmt.Errorf("освобождение места: %w", err)
	}
	return nil
}

// Size возвращает размер базы на диске вместе с журналом WAL.
func (s *Store) Size() int64 {
	var n int64
	for _, suffix := range []string{"", "-wal"} {
		if st, err := os.Stat(s.path + suffix); err == nil {
			n += st.Size()
		}
	}
	return n
}

// Backup пишет согласованную копию базы в новый файл, не останавливая запись.
func (s *Store) Backup(ctx context.Context, dst string) error {
	// Отдельное соединение: пул чтения открыт с query_only, а единственное соединение на запись
	// копирование заняло бы надолго.
	db, err := sql.Open("sqlite", dsn(s.path, false))
	if err != nil {
		return fmt.Errorf("копия базы: %w", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("копия базы: %w", err)
	}
	return nil
}
