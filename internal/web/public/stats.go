package public

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/domains"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// statsTTL is how long computed aggregates live: opening pages does not run queries over the whole history.
const statsTTL = time.Minute

// dash means there is no value.
const dash = "—"

// StatsSource provides statistics from the database.
type StatsSource interface {
	ProbeStats(ctx context.Context, now time.Time) (map[int64]store.Stats, error)
	ProbeIncidents(ctx context.Context, probeID int64, since time.Time, limit int) ([]store.ProbeIncident, error)
	Domains(ctx context.Context) ([]store.Domain, error)
}

type statsData struct {
	stats   map[int64]store.Stats
	domains map[string]store.Domain
}

type statsCache struct {
	mu   sync.Mutex
	at   time.Time
	data statsData
}

// statsData returns aggregates no older than a minute. A database error does not break the page: statuses are visible without them.
func (h *Handler) statsData(ctx context.Context) statsData {
	if h.Stats == nil {
		return statsData{}
	}
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	now := h.Now()
	if !h.cache.at.IsZero() && now.Sub(h.cache.at) < statsTTL && !now.Before(h.cache.at) {
		return h.cache.data
	}
	stats, err := h.Stats.ProbeStats(ctx, now)
	var list []store.Domain
	if err == nil {
		list, err = h.Stats.Domains(ctx)
	}
	if err != nil {
		if ctx.Err() == nil {
			h.Log.LogAttrs(ctx, slog.LevelError, "monitoring statistics", slog.Any("err", err))
		}
		return h.cache.data
	}
	d := statsData{stats: stats, domains: make(map[string]store.Domain, len(list))}
	for _, x := range list {
		d.domains[x.Name] = x
	}
	h.cache.data, h.cache.at = d, now
	return d
}

// ProbeInfo holds the probe settings and its statistics.
type ProbeInfo struct {
	Probe      config.Probe
	Settings   config.Settings
	Stats      store.Stats
	DomainName string // empty: domain expiry is not checked
	Domain     store.Domain
}

func (h *Handler) info(ctx context.Context, id int64) ProbeInfo {
	snap, data := h.Config.Get(), h.statsData(ctx)
	in := ProbeInfo{Settings: snap.Settings, Stats: data.stats[id]}
	for _, p := range snap.Probes {
		if p.ID != id {
			continue
		}
		in.Probe = p
		if name, ok := domains.ForProbe(p); ok && !snap.Settings.DomainCheckOff {
			in.DomainName, in.Domain = name, data.domains[name]
		}
	}
	// Periods longer than the retention period are not shown: there is no data for them.
	if snap.Settings.HourlyDays() < 30 && snap.Settings.RawDays() < 30 {
		in.Stats.Month = store.Ratio{}
	}
	return in
}

func (h *Handler) row(ctx context.Context, p state.ProbeView) Row {
	return NewRow(h.loc(), p, h.info(ctx, p.ProbeID), h.Now())
}

// Metrics is the uptime and latency for a monitoring row and the probe page.
type Metrics struct {
	Day, Week, Month string // «99.79%»
	Avg, P95         string // «38 ms»
}

func newMetrics(l *i18n.Locale, in ProbeInfo) Metrics {
	lat := func(d *time.Duration) string {
		if d == nil {
			return dash
		}
		return FormatLatency(l, *d)
	}
	s := in.Stats
	return Metrics{Day: l.Number(Percent(s.Day)), Week: l.Number(Percent(s.Week)), Month: l.Number(Percent(s.Month)), Avg: lat(s.Avg), P95: lat(s.P95)}
}

// Percent formats a share as "99.79%". It rounds down: 100% is possible only if there were no failures.
func Percent(r store.Ratio) string {
	switch {
	case r.Total == 0:
		return dash
	case r.OK == r.Total:
		return "100%"
	case r.OK == 0:
		return "0%"
	}
	n := r.OK * 10000 / r.Total
	return fmt.Sprintf("%d.%02d%%", n/100, n%100)
}

// hasIncidents means the 30-day incidents can be shown: the probe has been checked and the retention period is long enough.
func hasIncidents(in ProbeInfo) bool {
	return in.Settings.IncidentsDays() >= 30 && (in.Stats.Month.Total > 0 || in.Stats.Week.Total > 0 || in.Stats.Incidents.Count > 0)
}

func incidentsCell(l *i18n.Locale, in ProbeInfo) string {
	switch i := in.Stats.Incidents; {
	case !hasIncidents(in):
		return dash
	case i.Count == 0:
		return "0"
	default:
		return fmt.Sprintf("%d · %s", i.Count, alert.HumanDuration(l, i.Total))
	}
}

// Term is how much time is left before expiry.
type Term struct {
	Text string // "12 days", "expired", "unknown" or "—"
	Warn bool   // time to renew
}

func newTerm(l *i18n.Locale, until, now time.Time, warnDays int) Term {
	n := alert.DaysLeft(until, now)
	if n == 0 {
		return Term{Text: l.T("expired"), Warn: true}
	}
	return Term{Text: l.N("{n} day", "{n} days", n), Warn: n <= warnDays}
}

func certTerm(l *i18n.Locale, p state.ProbeView, in ProbeInfo, now time.Time) Term {
	if p.CertUntil == nil {
		return Term{Text: dash}
	}
	return newTerm(l, *p.CertUntil, now, alert.CertWarnDays(in.Probe))
}

func domainTerm(l *i18n.Locale, in ProbeInfo, now time.Time) Term {
	switch {
	case in.DomainName == "" || (in.Domain.CheckedAt == nil && in.Domain.ExpiresAt == nil):
		return Term{Text: dash}
	case in.Domain.ExpiresAt == nil:
		return Term{Text: l.T("unknown")}
	}
	return newTerm(l, *in.Domain.ExpiresAt, now, domains.WarnDays(in.Probe, in.Settings))
}
