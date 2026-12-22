package store

import (
	"context"
	"log/slog"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
)

// maintainLag is how long after the start of an hour the previous hour is rolled up:
// by then its results have been written.
const maintainLag = time.Minute

// Maintainer rolls up results once an hour and deletes data older than the retention periods.
type Maintainer struct {
	s    *Store
	cfg  func() *config.Snapshot
	clk  clock.Clock
	log  *slog.Logger
	wake chan struct{}
}

// NewMaintainer creates the background job. It starts after Run.
func (s *Store) NewMaintainer(cfg func() *config.Snapshot, clk clock.Clock, log *slog.Logger) *Maintainer {
	return &Maintainer{s: s, cfg: cfg, clk: clk, log: log, wake: make(chan struct{}, 1)}
}

// Wake asks to run the job now without waiting for a new hour.
func (m *Maintainer) Wake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Run performs the job at startup and then once an hour until ctx is canceled.
func (m *Maintainer) Run(ctx context.Context) {
	for {
		if err := m.Do(ctx); err != nil && ctx.Err() == nil {
			m.log.Error("summaries and cleanup", "err", err)
		}
		now := m.clk.Now()
		next := now.Truncate(time.Hour).Add(time.Hour + maintainLag)
		t := m.clk.NewTimer(next.Sub(now))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C():
		case <-m.wake:
			t.Stop()
		}
	}
}

// Do rolls up completed hours and cleans up old data. Rollups go first:
// raw data must not be deleted until it has been counted.
func (m *Maintainer) Do(ctx context.Context) error {
	now, st := m.clk.Now(), m.cfg().Settings
	if err := m.s.Rollup(ctx, now); err != nil {
		return err
	}
	n, err := m.s.Purge(ctx, CutoffsFor(st, now))
	if n != (Counts{}) {
		m.log.Info("old data deleted", "results", n.Results, "hourly", n.Hourly, "incidents", n.Incidents)
	}
	return err
}

// CutoffsFor returns the retention boundaries for the settings.
func CutoffsFor(st config.Settings, now time.Time) Cutoffs {
	return Cutoffs{Results: now.AddDate(0, 0, -st.RawDays()), Hourly: now.AddDate(0, 0, -st.HourlyDays()),
		Incidents: now.AddDate(0, 0, -st.IncidentsDays())}
}
