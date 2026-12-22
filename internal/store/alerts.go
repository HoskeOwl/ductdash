package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/HoskeOwl/ductdash/internal/notify"
)

// Incident kinds.
const (
	IncidentDown     = "down"
	IncidentDegraded = "degraded"
)

// Incident is a probe failure from start to recovery.
type Incident struct {
	ID        int64
	ProbeID   int64
	Kind      string // down or degraded
	StartedAt time.Time
	EndedAt   *time.Time
	Cause     string
}

// Target is the group and channel an event is sent to.
type Target struct {
	GroupID   int64
	ChannelID int64
}

// DeferredEvent is an event waiting for a digest.
type DeferredEvent struct {
	NotificationID int64
	Target
	Incident  Incident
	ProbeName string
}

// ReminderTarget is a channel that got "down" for an incident that is still open.
type ReminderTarget struct {
	Target
	Incident  Incident
	ProbeName string
	Last      time.Time // last message about the incident
	QueueBusy bool      // the channel queue has undelivered messages
}

// AlertTx holds the incident operations inside a single write transaction.
type AlertTx struct {
	tx      *sql.Tx
	changed bool
}

// UpdateAlerts runs fn in a write transaction. changed reports that the data has changed.
func (s *Store) UpdateAlerts(ctx context.Context, fn func(*AlertTx) error) (changed bool, err error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	a := &AlertTx{tx: tx}
	if err := fn(a); err != nil {
		return false, err
	}
	if !a.changed {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

func (a *AlertTx) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	res, err := a.tx.ExecContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		a.changed = true
	}
	return res, nil
}

// insert returns the id of the new row, or 0 if no row was inserted.
func (a *AlertTx) insert(ctx context.Context, q string, args ...any) (int64, error) {
	res, err := a.exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil
	}
	return res.LastInsertId()
}

// OpenIncident returns the open incident of a probe or nil.
func (a *AlertTx) OpenIncident(ctx context.Context, probeID int64) (*Incident, error) {
	in := Incident{ProbeID: probeID}
	var started int64
	err := a.tx.QueryRowContext(ctx, `SELECT id, kind, started_at, cause FROM incidents
		WHERE probe_id = ? AND ended_at IS NULL`, probeID).Scan(&in.ID, &in.Kind, &started, &in.Cause)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the incident of probe %d: %w", probeID, err)
	}
	in.StartedAt = unix(started)
	return &in, nil
}

// CreateIncident opens an incident. It returns nil if the probe is no longer in the database.
func (a *AlertTx) CreateIncident(ctx context.Context, in Incident) (*Incident, error) {
	id, err := a.insert(ctx, `INSERT INTO incidents (probe_id, kind, started_at, cause)
		SELECT ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM probes WHERE id = ?)`,
		in.ProbeID, in.Kind, in.StartedAt.Unix(), in.Cause, in.ProbeID)
	if err != nil {
		return nil, fmt.Errorf("creating an incident for probe %d: %w", in.ProbeID, err)
	}
	if id == 0 {
		return nil, nil
	}
	in.ID = id
	return &in, nil
}

// EscalateIncident turns "slow" into "down": the incident stays the same,
// so those who only got "slow" also learn about the recovery.
func (a *AlertTx) EscalateIncident(ctx context.Context, id int64, at time.Time, cause string) error {
	if _, err := a.exec(ctx, `UPDATE incidents SET kind = 'down', started_at = ?, cause = ? WHERE id = ?`,
		at.Unix(), cause, id); err != nil {
		return fmt.Errorf("updating incident %d: %w", id, err)
	}
	return nil
}

// CloseIncident closes an incident.
func (a *AlertTx) CloseIncident(ctx context.Context, id int64, at time.Time) error {
	if _, err := a.exec(ctx, `UPDATE incidents SET ended_at = ? WHERE id = ? AND ended_at IS NULL`, at.Unix(), id); err != nil {
		return fmt.Errorf("closing incident %d: %w", id, err)
	}
	return nil
}

// Notified returns where "down" or "slow" was sent for the incident.
func (a *AlertTx) Notified(ctx context.Context, incidentID int64) ([]Target, error) {
	rows, err := a.tx.QueryContext(ctx, `SELECT DISTINCT group_id, channel_id FROM notifications
		WHERE incident_id = ? AND kind IN ('down', 'degraded') ORDER BY group_id, channel_id`, incidentID)
	if err != nil {
		return nil, fmt.Errorf("reading notifications of incident %d: %w", incidentID, err)
	}
	var out []Target
	if err := scanAll(rows, func() error {
		var t Target
		if err := rows.Scan(&t.GroupID, &t.ChannelID); err != nil {
			return err
		}
		out = append(out, t)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading notifications of incident %d: %w", incidentID, err)
	}
	return out, nil
}

// AddNotification marks an incident event for a group and a channel. It returns 0 if the event is already
// marked (deduplication key) or the group or channel no longer exists.
func (a *AlertTx) AddNotification(ctx context.Context, incidentID int64, kind string, t Target, at time.Time, deferredUntil *time.Time) (int64, error) {
	var until sql.NullInt64
	if deferredUntil != nil {
		until = sql.NullInt64{Int64: deferredUntil.Unix(), Valid: true}
	}
	id, err := a.insert(ctx, `INSERT INTO notifications (incident_id, kind, group_id, channel_id, created_at, deferred_until)
		SELECT ?, ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM notify_groups WHERE id = ?) AND EXISTS (SELECT 1 FROM notify_channels WHERE id = ?)
		ON CONFLICT (incident_id, kind, group_id, channel_id) DO NOTHING`,
		incidentID, kind, t.GroupID, t.ChannelID, at.Unix(), until, t.GroupID, t.ChannelID)
	if err != nil {
		return 0, fmt.Errorf("saving notification: %w", err)
	}
	return id, nil
}

// Enqueue puts a message in the channel queue and links events to it.
func (a *AlertTx) Enqueue(ctx context.Context, t Target, m notify.Message, at time.Time, notificationIDs ...int64) error {
	payload, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("message: %w", err)
	}
	id, err := a.insert(ctx, `INSERT INTO outbox (channel_id, group_id, payload, created_at, next_at)
		SELECT ?, (SELECT id FROM notify_groups WHERE id = ?), ?, ?, ? WHERE EXISTS (SELECT 1 FROM notify_channels WHERE id = ?)`,
		t.ChannelID, t.GroupID, string(payload), at.Unix(), at.Unix(), t.ChannelID)
	if err != nil {
		return fmt.Errorf("adding to the queue: %w", err)
	}
	if id == 0 {
		return nil
	}
	for _, n := range notificationIDs {
		if _, err := a.exec(ctx, `UPDATE notifications SET outbox_id = ?, deferred_until = NULL WHERE id = ?`, id, n); err != nil {
			return fmt.Errorf("linking to the queue: %w", err)
		}
	}
	return nil
}

const incidentCols = `i.id, i.probe_id, i.kind, i.started_at, i.ended_at, i.cause, p.name`

func scanIncident(rows *sql.Rows, in *Incident, name *string, rest ...any) error {
	var started int64
	var ended sql.NullInt64
	if err := rows.Scan(append([]any{&in.ID, &in.ProbeID, &in.Kind, &started, &ended, &in.Cause, name}, rest...)...); err != nil {
		return err
	}
	in.StartedAt = unix(started)
	in.EndedAt = unixPtr(ended)
	return nil
}

// DueDeferred returns the deferred events whose quiet hours have ended.
func (a *AlertTx) DueDeferred(ctx context.Context, now time.Time) ([]DeferredEvent, error) {
	rows, err := a.tx.QueryContext(ctx, `SELECT `+incidentCols+`, n.id, n.group_id, n.channel_id
		FROM notifications n JOIN incidents i ON i.id = n.incident_id JOIN probes p ON p.id = i.probe_id
		WHERE n.deferred_until <= ? ORDER BY n.group_id, n.channel_id, i.started_at, i.id, n.id`, now.Unix())
	if err != nil {
		return nil, fmt.Errorf("reading deferred notifications: %w", err)
	}
	var out []DeferredEvent
	if err := scanAll(rows, func() error {
		var e DeferredEvent
		if err := scanIncident(rows, &e.Incident, &e.ProbeName, &e.NotificationID, &e.GroupID, &e.ChannelID); err != nil {
			return err
		}
		out = append(out, e)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading deferred notifications: %w", err)
	}
	return out, nil
}

// ReminderTargets returns the channels that got "down" for open incidents.
// The last message time is shared by the channel: if it belongs to two groups, only one reminder comes.
func (a *AlertTx) ReminderTargets(ctx context.Context) ([]ReminderTarget, error) {
	rows, err := a.tx.QueryContext(ctx, `SELECT `+incidentCols+`, n.group_id, n.channel_id,
			(SELECT max(max(x.created_at, coalesce(x.reminded_at, 0))) FROM notifications x
				WHERE x.incident_id = n.incident_id AND x.channel_id = n.channel_id AND x.kind = 'down'),
			EXISTS (SELECT 1 FROM outbox o WHERE o.channel_id = n.channel_id)
		FROM notifications n JOIN incidents i ON i.id = n.incident_id JOIN probes p ON p.id = i.probe_id
		WHERE i.ended_at IS NULL AND i.kind = 'down' AND n.kind = 'down' AND n.deferred_until IS NULL
		ORDER BY i.started_at, i.id, n.group_id, n.channel_id`)
	if err != nil {
		return nil, fmt.Errorf("reading reminders: %w", err)
	}
	var out []ReminderTarget
	if err := scanAll(rows, func() error {
		var r ReminderTarget
		var last int64
		if err := scanIncident(rows, &r.Incident, &r.ProbeName, &r.GroupID, &r.ChannelID, &last, &r.QueueBusy); err != nil {
			return err
		}
		r.Last = unix(last)
		out = append(out, r)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading reminders: %w", err)
	}
	return out, nil
}

// MarkReminded stores the reminder time for a channel.
func (a *AlertTx) MarkReminded(ctx context.Context, incidentID, channelID int64, at time.Time) error {
	if _, err := a.exec(ctx, `UPDATE notifications SET reminded_at = ?
		WHERE incident_id = ? AND channel_id = ? AND kind = 'down'`, at.Unix(), incidentID, channelID); err != nil {
		return fmt.Errorf("saving reminder: %w", err)
	}
	return nil
}

func unix(sec int64) time.Time { return time.Unix(sec, 0).UTC() }

func unixPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := unix(v.Int64)
	return &t
}

// DownAlert is an open incident for a banner on the monitoring page.
type DownAlert struct {
	ProbeID   int64
	StartedAt time.Time
	Cause     string
	// NotifiedAt is when the first channel accepted "down"; nil if none has yet.
	NotifiedAt *time.Time
	// DeferredUntil is when the digest will come if the message is deferred for quiet hours.
	DeferredUntil *time.Time
}

// ChannelAlert is a channel that does not deliver messages.
type ChannelAlert struct {
	ID      int64
	Channel string
	Error   string // cause of the last failure, without the token
	Since   time.Time
	Queued  int        // messages in the queue
	NextAt  *time.Time // next attempt
	Dropped int        // messages dropped: not delivered within a day
}

// OpenAlerts reads the data for the banners: probes that are down and channels that do not work.
func (s *Store) OpenAlerts(ctx context.Context) ([]DownAlert, []ChannelAlert, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT i.probe_id, i.started_at, i.cause, min(n.sent_at), min(n.deferred_until)
		FROM incidents i LEFT JOIN notifications n ON n.incident_id = i.id AND n.kind = 'down'
		WHERE i.ended_at IS NULL AND i.kind = 'down' GROUP BY i.id ORDER BY i.started_at, i.id`)
	if err != nil {
		return nil, nil, fmt.Errorf("reading open incidents: %w", err)
	}
	var down []DownAlert
	if err := scanAll(rows, func() error {
		var d DownAlert
		var started int64
		var sent, until sql.NullInt64
		if err := rows.Scan(&d.ProbeID, &started, &d.Cause, &sent, &until); err != nil {
			return err
		}
		d.StartedAt, d.NotifiedAt, d.DeferredUntil = unix(started), unixPtr(sent), unixPtr(until)
		down = append(down, d)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("reading open incidents: %w", err)
	}

	rows, err = s.r.QueryContext(ctx, `SELECT c.id, c.name, f.last_error, f.since, f.dropped,
			(SELECT count(*) FROM outbox o WHERE o.channel_id = c.id),
			(SELECT o.next_at FROM outbox o WHERE o.channel_id = c.id ORDER BY o.id LIMIT 1)
		FROM channel_failures f JOIN notify_channels c ON c.id = f.channel_id ORDER BY c.name`)
	if err != nil {
		return nil, nil, fmt.Errorf("reading delivery failures: %w", err)
	}
	var failed []ChannelAlert
	if err := scanAll(rows, func() error {
		var c ChannelAlert
		var since int64
		var next sql.NullInt64
		if err := rows.Scan(&c.ID, &c.Channel, &c.Error, &since, &c.Dropped, &c.Queued, &next); err != nil {
			return err
		}
		c.Since, c.NextAt = unix(since), unixPtr(next)
		failed = append(failed, c)
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("reading delivery failures: %w", err)
	}
	return down, failed, nil
}
