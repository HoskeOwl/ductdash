package store

import (
	"context"
	"log/slog"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
)

// maintainLag — через сколько после начала часа сворачивается прошедший час:
// к этому времени его результаты уже записаны.
const maintainLag = time.Minute

// Maintainer раз в час сворачивает результаты в сводки и удаляет данные старше сроков хранения.
type Maintainer struct {
	s    *Store
	cfg  func() *config.Snapshot
	clk  clock.Clock
	log  *slog.Logger
	wake chan struct{}
}

// NewMaintainer создаёт фоновую задачу. Она начинается после Run.
func (s *Store) NewMaintainer(cfg func() *config.Snapshot, clk clock.Clock, log *slog.Logger) *Maintainer {
	return &Maintainer{s: s, cfg: cfg, clk: clk, log: log, wake: make(chan struct{}, 1)}
}

// Wake просит выполнить задачу сейчас, не дожидаясь нового часа.
func (m *Maintainer) Wake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Run выполняет задачу при запуске и затем раз в час до отмены ctx.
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

// Do сворачивает законченные часы и чистит старое. Сводки идут первыми:
// сырые данные нельзя удалить, пока они не посчитаны.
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

// CutoffsFor возвращает границы хранения по настройкам.
func CutoffsFor(st config.Settings, now time.Time) Cutoffs {
	return Cutoffs{Results: now.AddDate(0, 0, -st.RawDays()), Hourly: now.AddDate(0, 0, -st.HourlyDays()),
		Incidents: now.AddDate(0, 0, -st.IncidentsDays())}
}
