package public

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

type apiStatus struct {
	At        time.Time  `json:"at"`
	Attention int        `json:"attention"` // probes in DOWN and DEGRADED
	Probes    []apiProbe `json:"probes"`
}

type apiProbe struct {
	ID        int64         `json:"id"`
	Name      string        `json:"name"`
	Type      string        `json:"type"`
	Status    state.Status  `json:"status"`
	Since     time.Time     `json:"since"`
	LatencyMS *int64        `json:"latency_ms"` // last check; null if it failed
	Uptime    apiUptime     `json:"uptime"`
	AvgMS     *int64        `json:"avg_ms"` // over 24 hours, successful checks only
	P95MS     *int64        `json:"p95_ms"`
	Incidents *apiIncidents `json:"incidents_30d"`
	CertUntil *time.Time    `json:"cert_until"`
	Domain    *apiDomain    `json:"domain"`
}

// apiUptime is the percentage of successful checks; null if there is no data.
type apiUptime struct {
	Day   *float64 `json:"24h"`
	Week  *float64 `json:"7d"`
	Month *float64 `json:"30d"`
}

type apiIncidents struct {
	Count    int   `json:"count"`
	TotalS   int64 `json:"downtime_s"`
	LongestS int64 `json:"longest_s"`
}

type apiDomain struct {
	Name  string     `json:"name"`
	Until *time.Time `json:"until"`
}

func millis(d *time.Duration) *int64 {
	if d == nil {
		return nil
	}
	ms := d.Milliseconds()
	return &ms
}

func percentOf(r store.Ratio) *float64 {
	if r.Total == 0 {
		return nil
	}
	p := float64(r.OK) * 100 / float64(r.Total)
	return &p
}

// API returns statuses in JSON for scripts and widgets. Probe addresses and headers are not exposed: they may contain tokens.
func (h *Handler) API(w http.ResponseWriter, r *http.Request) {
	out := apiStatus{At: h.Now().UTC().Truncate(time.Second), Attention: h.Tracker.Attention(), Probes: []apiProbe{}}
	for _, p := range h.Tracker.All() {
		in := h.info(r.Context(), p.ProbeID)
		s := in.Stats
		a := apiProbe{ID: p.ProbeID, Name: p.Name, Type: in.Probe.Type, Status: p.Status, Since: p.Since.UTC().Truncate(time.Second),
			LatencyMS: millis(p.LastLatency), Uptime: apiUptime{percentOf(s.Day), percentOf(s.Week), percentOf(s.Month)},
			AvgMS: millis(s.Avg), P95MS: millis(s.P95), CertUntil: p.CertUntil}
		if hasIncidents(in) {
			a.Incidents = &apiIncidents{s.Incidents.Count, int64(s.Incidents.Total / time.Second), int64(s.Incidents.Longest / time.Second)}
		}
		if in.DomainName != "" {
			a.Domain = &apiDomain{in.DomainName, in.Domain.ExpiresAt}
		}
		out.Probes = append(out.Probes, a)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}
