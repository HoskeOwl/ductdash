package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

// FlushInterval is how often check results are written in a batch.
const FlushInterval = 5 * time.Second

// LoadProbeStates reads the saved probe states.
func (s *Store) LoadProbeStates(ctx context.Context) ([]state.Snapshot, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT probe_id, status, since, fail_streak, ok_streak, slow_streak,
		last_latency_ms, cert_until FROM probe_state ORDER BY probe_id`)
	if err != nil {
		return nil, fmt.Errorf("reading probe states: %w", err)
	}
	defer rows.Close()
	var out []state.Snapshot
	for rows.Next() {
		var (
			sn        state.Snapshot
			st        string
			since     int64
			lat, cert sql.NullInt64
		)
		if err := rows.Scan(&sn.ProbeID, &st, &since, &sn.FailStreak, &sn.OKStreak, &sn.SlowStreak, &lat, &cert); err != nil {
			return nil, fmt.Errorf("reading probe states: %w", err)
		}
		sn.Status = state.Status(st)
		sn.Since = time.Unix(since, 0).UTC()
		if lat.Valid {
			d := time.Duration(lat.Int64) * time.Millisecond
			sn.LastLatency = &d
		}
		if cert.Valid {
			t := time.Unix(cert.Int64, 0).UTC()
			sn.CertUntil = &t
		}
		out = append(out, sn)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading probe states: %w", err)
	}
	return out, nil
}

// Alerter handles state changes: incidents and notifications.
type Alerter interface {
	// HandleTransition is called in the same transaction that writes the probe state:
	// after a restart the state, the incident and the message queue are always consistent.
	HandleTransition(ctx context.Context, tx *AlertTx, tr state.Transition) error
	// Committed is called after committing a transaction that contained state changes.
	Committed()
}

const (
	// maxFlushTries: after this many failed writes in a row, state changes are dropped.
	maxFlushTries = 10
	// maxPending is how many results to keep in memory while the database does not accept writes.
	maxPending = 5000
)

// ResultWriter accumulates results and writes them in a batch once per FlushInterval.
// A state change is written immediately together with everything accumulated.
type ResultWriter struct {
	s    *Store
	al   Alerter
	clk  clock.Clock
	log  *slog.Logger
	in   chan state.Update
	done chan struct{}
}

// NewResultWriter creates a writer. Writing starts after Run.
func (s *Store) NewResultWriter(clk clock.Clock, log *slog.Logger) *ResultWriter {
	return &ResultWriter{s: s, clk: clk, log: log, in: make(chan state.Update, 256), done: make(chan struct{})}
}

// SetAlerter sets the state change handler. It is called before Run.
func (w *ResultWriter) SetAlerter(a Alerter) { w.al = a }

// Save puts a change in the queue. After the writer stops, changes are dropped.
func (w *ResultWriter) Save(u state.Update) {
	select {
	case w.in <- u:
	case <-w.done:
	}
}

// Run writes the queue to the database until ctx is canceled, then writes the rest and returns.
func (w *ResultWriter) Run(ctx context.Context) {
	defer close(w.done)
	var b batch
	t := w.clk.NewTimer(FlushInterval)
	defer func() { t.Stop() }()
	for {
		select {
		case u := <-w.in:
			b.add(u)
			if u.Transition != nil {
				w.flush(&b)
			}
		case <-t.C():
			w.flush(&b)
			t = w.clk.NewTimer(FlushInterval)
		case <-ctx.Done():
			for {
				select {
				case u := <-w.in:
					b.add(u)
					continue
				default:
				}
				break
			}
			w.flush(&b)
			return
		}
	}
}

type batch struct {
	results []probe.Result
	states  map[int64]state.Snapshot
	// transitions are the state changes in order of appearance.
	transitions []state.Transition
	tries       int
}

func (b *batch) add(u state.Update) {
	if u.Result != nil {
		b.results = append(b.results, *u.Result)
	}
	if b.states == nil {
		b.states = map[int64]state.Snapshot{}
	}
	b.states[u.State.ProbeID] = u.State
	if u.Transition != nil {
		b.transitions = append(b.transitions, *u.Transition)
	}
}

func (w *ResultWriter) flush(b *batch) {
	if len(b.results) == 0 && len(b.states) == 0 {
		return
	}
	// A separate context: the rest is written even after the main one is canceled.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := w.s.writeBatch(ctx, b.results, b.states, b.transitions, w.al); err != nil {
		b.tries++
		w.log.Error("saving check results", "results", len(b.results), "transitions", len(b.transitions), "try", b.tries, "err", err)
		// The batch stays until the next attempt: a lost state change is a lost alert.
		if n := len(b.results) - maxPending; n > 0 {
			b.results = append(b.results[:0], b.results[n:]...)
		}
		if b.tries >= maxFlushTries && len(b.transitions) > 0 {
			w.log.Error("status changes dropped, no notifications will be sent for them", "transitions", len(b.transitions))
			b.transitions, b.tries = nil, 0
		}
		return
	}
	if w.al != nil && len(b.transitions) > 0 {
		w.al.Committed()
	}
	b.results, b.transitions, b.tries = b.results[:0], b.transitions[:0], 0
	clear(b.states)
}

func (s *Store) writeBatch(ctx context.Context, results []probe.Result, states map[int64]state.Snapshot,
	transitions []state.Transition, al Alerter) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// The probe may have disappeared from the settings while the result was waiting to be written: we skip such rows.
	insRes, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO results (probe_id, ts, ok, degraded, latency_ms, code, err)
		SELECT ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM probes WHERE id = ?)`)
	if err != nil {
		return fmt.Errorf("preparing results: %w", err)
	}
	defer insRes.Close()
	for _, r := range results {
		if _, err := insRes.ExecContext(ctx, r.ProbeID, r.At.Unix(), r.OK, r.Degraded, r.Latency.Milliseconds(),
			r.Code, r.Err, r.ProbeID); err != nil {
			return fmt.Errorf("saving a result of probe %d: %w", r.ProbeID, err)
		}
	}
	insState, err := tx.PrepareContext(ctx, `INSERT INTO probe_state (probe_id, status, since, fail_streak, ok_streak,
			slow_streak, last_latency_ms, cert_until)
		SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM probes WHERE id = ?)
		ON CONFLICT (probe_id) DO UPDATE SET status = excluded.status, since = excluded.since,
			fail_streak = excluded.fail_streak, ok_streak = excluded.ok_streak, slow_streak = excluded.slow_streak,
			last_latency_ms = excluded.last_latency_ms, cert_until = excluded.cert_until`)
	if err != nil {
		return fmt.Errorf("preparing probe_state: %w", err)
	}
	defer insState.Close()
	for id, sn := range states {
		var lat, cert sql.NullInt64
		if sn.LastLatency != nil {
			lat = sql.NullInt64{Int64: sn.LastLatency.Milliseconds(), Valid: true}
		}
		if sn.CertUntil != nil {
			cert = sql.NullInt64{Int64: sn.CertUntil.Unix(), Valid: true}
		}
		if _, err := insState.ExecContext(ctx, id, string(sn.Status), sn.Since.Unix(), sn.FailStreak, sn.OKStreak,
			sn.SlowStreak, lat, cert, id); err != nil {
			return fmt.Errorf("saving the state of probe %d: %w", id, err)
		}
	}
	if al != nil {
		a := &AlertTx{tx: tx}
		for _, tr := range transitions {
			if err := al.HandleTransition(ctx, a, tr); err != nil {
				return fmt.Errorf("notifications of probe %d: %w", tr.ProbeID, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}
