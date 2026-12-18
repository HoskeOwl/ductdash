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
	Hourly    time.Time
	Incidents time.Time
}

// Counts — сколько строк удаляется: проверки, почасовые сводки, закрытые инциденты.
type Counts struct{ Results, Hourly, Incidents int64 }

const (
	// purgeChunk — сколько строк удаляется за одну транзакцию, чтобы не держать запись надолго.
	purgeChunk = 10000
	// vacuumChunk — сколько страниц возвращается файловой системе за одну транзакцию.
	vacuumChunk = 2000
)

// CountOlder считает строки, которые удалит Purge.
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

// Purge удаляет старые строки порциями: между ними успевают записаться результаты проверок.
// Вместе с инцидентом удаляется история его уведомлений. Открытые инциденты не удаляются.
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
	// Ключ таблиц начинается с probe_id, поэтому удаляем по пробам: так запрос идёт по ключу.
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

// vacuum возвращает свободные страницы файловой системе, тоже порциями.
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
			break // база без auto_vacuum
		}
	}
	return err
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
func (s *Store) Backup(ctx context.Context, dst string) error { return BackupFile(ctx, s.path, dst) }

// BackupFile копирует базу src, не применяя к ней миграции: её может держать открытой сервер другой версии.
func BackupFile(ctx context.Context, src, dst string) error {
	// Отдельное соединение: пул чтения открыт с query_only, а единственное соединение на запись
	// копирование заняло бы надолго.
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
