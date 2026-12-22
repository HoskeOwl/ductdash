// Package alert turns probe state changes into incidents and messages:
// deduplication, quiet hours, digest and reminders.
package alert

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// TickInterval is how often reminders and the end of quiet hours are checked.
const TickInterval = 10 * time.Second

// Options holds the Engine dependencies.
type Options struct {
	Store  *store.Store
	Config func() *config.Snapshot
	// Locale is the currently selected message language. Without it messages are in English.
	Locale func() *i18n.Locale
	Clock  clock.Clock
	Log    *slog.Logger
	// Changed is called when incidents or messages have appeared in the database.
	Changed func()
}

// Engine keeps incidents and queues messages.
type Engine struct{ o Options }

// New creates an Engine.
func New(o Options) *Engine {
	if o.Changed == nil {
		o.Changed = func() {}
	}
	if o.Locale == nil {
		o.Locale = i18n.English
	}
	return &Engine{o: o}
}

var _ store.Alerter = (*Engine)(nil)

// Committed implements store.Alerter.
func (e *Engine) Committed() { e.o.Changed() }

// Run sends reminders and digests until ctx is canceled.
func (e *Engine) Run(ctx context.Context) {
	for {
		if err := e.Tick(ctx); err != nil && ctx.Err() == nil {
			e.o.Log.Error("reminders and digests", "err", err)
		}
		t := e.o.Clock.NewTimer(TickInterval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C():
		}
	}
}

// Tick queues the digests whose quiet hours have ended, the reminders that are due
// and the warnings about certificate and domain expiry.
func (e *Engine) Tick(ctx context.Context) error {
	snap, now := e.o.Config(), e.o.Clock.Now()
	changed, err := e.o.Store.UpdateAlerts(ctx, func(tx *store.AlertTx) error {
		if err := e.flushDeferred(ctx, tx, snap, now); err != nil {
			return err
		}
		if err := e.remind(ctx, tx, snap, now); err != nil {
			return err
		}
		return e.expiry(ctx, tx, snap, now)
	})
	if changed {
		e.o.Changed()
	}
	return err
}

// Silent reports whether the group is in quiet hours. The sender checks this at send time.
func (e *Engine) Silent(groupID int64, now time.Time) bool {
	snap := e.o.Config()
	for _, g := range snap.Groups {
		if g.ID == groupID {
			_, quiet := quietUntil(g, now, snap.Settings.Location())
			return quiet
		}
	}
	return false
}

// HandleTransition implements store.Alerter following the "Probe states" table.
func (e *Engine) HandleTransition(ctx context.Context, tx *store.AlertTx, tr state.Transition) error {
	snap := e.o.Config()
	// The digest for quiet hours that have ended must go out before the new event.
	if err := e.flushDeferred(ctx, tx, snap, e.o.Clock.Now()); err != nil {
		return err
	}
	in, err := tx.OpenIncident(ctx, tr.ProbeID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(snap.Probes, func(p config.Probe) bool { return p.ID == tr.ProbeID })
	if i < 0 {
		return nil // the probe was deleted, the database will delete its incidents
	}
	p, loc := snap.Probes[i], snap.Settings.Location()

	switch tr.To {
	case state.Down:
		switch {
		case in == nil:
			in, err = tx.CreateIncident(ctx, store.Incident{ProbeID: p.ID, Kind: store.IncidentDown, StartedAt: tr.At, Cause: cause(tr.Result)})
			if err != nil || in == nil {
				return err
			}
		case in.Kind == store.IncidentDegraded:
			in.Kind, in.StartedAt, in.Cause = store.IncidentDown, tr.At, cause(tr.Result)
			if err := tx.EscalateIncident(ctx, in.ID, in.StartedAt, in.Cause); err != nil {
				return err
			}
		}
		return e.send(ctx, tx, snap, in.ID, e.subscribers(snap, p, notify.KindDown), downText(e.o.Locale(), p.Name, *in, loc))

	case state.Degraded:
		if in != nil && in.Kind == store.IncidentDown {
			return e.recover(ctx, tx, snap, p, *in, tr.At, true)
		}
		if in == nil {
			in, err = tx.CreateIncident(ctx, store.Incident{ProbeID: p.ID, Kind: store.IncidentDegraded, StartedAt: tr.At,
				Cause: "Response time " + seconds(tr.Result.Latency)})
			if err != nil || in == nil {
				return err
			}
		}
		return e.send(ctx, tx, snap, in.ID, e.subscribers(snap, p, notify.KindDegraded), degradedText(e.o.Locale(), p.Name, *in, loc))

	case state.Up:
		if in == nil {
			return nil
		}
		return e.recover(ctx, tx, snap, p, *in, tr.At, false)

	default: // PAUSED and a reset to UNKNOWN: the incident is closed without a message
		if in == nil {
			return nil
		}
		return tx.CloseIncident(ctx, in.ID, tr.At)
	}
}

// seconds formats a duration for the message text: "1.9 s".
func seconds(d time.Duration) string {
	if d < time.Second {
		return strconv.FormatInt(d.Milliseconds(), 10) + " ms"
	}
	return strings.TrimSuffix(strconv.FormatFloat(d.Seconds(), 'f', 1, 64), ".0") + " s"
}

// recover closes the incident and reports it wherever "down" or "slow" was sent.
func (e *Engine) recover(ctx context.Context, tx *store.AlertTx, snap *config.Snapshot, p config.Probe, in store.Incident, at time.Time, slow bool) error {
	if err := tx.CloseIncident(ctx, in.ID, at); err != nil {
		return err
	}
	notified, err := tx.Notified(ctx, in.ID)
	if err != nil {
		return err
	}
	var to []recipient
	for _, t := range notified {
		i := slices.IndexFunc(snap.Groups, func(g config.Group) bool { return g.ID == t.GroupID })
		if i >= 0 && slices.Contains(snap.Groups[i].Events, notify.KindUp) {
			to = append(to, recipient{group: snap.Groups[i], channelID: t.ChannelID})
		}
	}
	return e.send(ctx, tx, snap, in.ID, to, upText(e.o.Locale(), p.Name, in, at, slow, snap.Settings.Location()))
}

type recipient struct {
	group     config.Group
	channelID int64
}

// subscribers returns the probe groups subscribed to the event, together with their channels.
func (e *Engine) subscribers(snap *config.Snapshot, p config.Probe, kind string) []recipient {
	var out []recipient
	for _, g := range snap.Groups {
		if !slices.Contains(p.Notify, g.Name) || !slices.Contains(g.Events, kind) {
			continue
		}
		for _, c := range snap.Channels {
			if slices.Contains(g.Channels, c.Name) {
				out = append(out, recipient{group: g, channelID: c.ID})
			}
		}
	}
	return out
}

// send marks the event for each group and queues the messages. If one channel belongs
// to several groups, it gets a single message, following the "loudest" group:
// with sound, then silent, then deferred to the digest.
func (e *Engine) send(ctx context.Context, tx *store.AlertTx, snap *config.Snapshot, incidentID int64, to []recipient, m notify.Message) error {
	now, loc := e.o.Clock.Now(), snap.Settings.Location()
	type plan struct {
		recipient
		rank  int
		until time.Time
	}
	plans := make([]plan, 0, len(to))
	for _, r := range to {
		pl := plan{recipient: r}
		if until, quiet := quietUntil(r.group, now, loc); quiet {
			pl.rank, pl.until = 1, until
			if r.group.QuietMode == modeDefer {
				pl.rank = 2
			}
		}
		plans = append(plans, pl)
	}
	slices.SortStableFunc(plans, func(a, b plan) int { return a.rank - b.rank })

	covered := map[int64]bool{}
	for _, pl := range plans {
		t := store.Target{GroupID: pl.group.ID, ChannelID: pl.channelID}
		var until *time.Time
		if pl.rank == 2 && !covered[pl.channelID] {
			until = &pl.until
		}
		id, err := tx.AddNotification(ctx, incidentID, m.Kind, t, now, until)
		if err != nil {
			return err
		}
		if id == 0 || covered[pl.channelID] {
			continue
		}
		covered[pl.channelID] = true
		if until != nil {
			continue
		}
		if err := tx.Enqueue(ctx, t, m, now, id); err != nil {
			return err
		}
	}
	return nil
}

// flushDeferred builds the digests: one per group and channel.
func (e *Engine) flushDeferred(ctx context.Context, tx *store.AlertTx, snap *config.Snapshot, now time.Time) error {
	events, err := tx.DueDeferred(ctx, now)
	if err != nil {
		return err
	}
	for len(events) > 0 {
		n := 1
		for n < len(events) && events[n].Target == events[0].Target {
			n++
		}
		part := events[:n]
		events = events[n:]
		ids := make([]int64, n)
		for i, ev := range part {
			ids[i] = ev.NotificationID
		}
		if err := tx.Enqueue(ctx, part[0].Target, digestText(e.o.Locale(), part, now, snap.Settings.Location()), now, ids...); err != nil {
			return err
		}
		for _, ev := range part {
			// The digest has already said that the probe is down: the next reminder comes after a full interval.
			if ev.Incident.EndedAt == nil {
				if err := tx.MarkReminded(ctx, ev.Incident.ID, ev.ChannelID, now); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// remind queues reminders for open incidents.
func (e *Engine) remind(ctx context.Context, tx *store.AlertTx, snap *config.Snapshot, now time.Time) error {
	if !slices.ContainsFunc(snap.Groups, func(g config.Group) bool { return g.RemindEvery > 0 }) {
		return nil
	}
	targets, err := tx.ReminderTargets(ctx)
	if err != nil {
		return err
	}
	loc := snap.Settings.Location()
	type key struct{ incident, channel int64 }
	done := map[key]bool{}
	for _, r := range targets {
		k := key{r.Incident.ID, r.ChannelID}
		i := slices.IndexFunc(snap.Groups, func(g config.Group) bool { return g.ID == r.GroupID })
		// While the channel has undelivered messages, reminders would only make the queue longer.
		if i < 0 || done[k] || r.QueueBusy {
			continue
		}
		g := snap.Groups[i]
		if g.RemindEvery <= 0 || now.Before(r.Last.Add(time.Duration(g.RemindEvery)*time.Second)) {
			continue
		}
		if _, quiet := quietUntil(g, now, loc); quiet && g.QuietMode == modeDefer {
			continue
		}
		done[k] = true
		if err := tx.Enqueue(ctx, r.Target, reminderText(e.o.Locale(), r.ProbeName, r.Incident, now, loc), now); err != nil {
			return err
		}
		if err := tx.MarkReminded(ctx, r.Incident.ID, r.ChannelID, now); err != nil {
			return err
		}
	}
	return nil
}
