package public

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

// Tracker provides the current state of the probes.
type Tracker interface {
	All() []state.ProbeView
	Get(id int64) (state.ProbeView, bool)
	Recent(id int64) []probe.Result
	Attention() int
}

// StatusView is the monitoring page data.
type StatusView struct {
	Summary string
	Banners []Banner
	Blocks  []Block
	Empty   bool
	// CertDays and DomainDays are how many days ahead warnings come, for the line under the table.
	CertDays, DomainDays int
}

// Block is a block of probes. Probes outside blocks come last; while there are no blocks, they have no heading either.
type Block struct {
	Name string
	Rows []Row
}

// otherProbes is the heading of the probes outside blocks when there are blocks next to them.
var otherProbes = i18n.K("Other probes")

// Row is a monitoring row. The same fragment serves the first render and SSE.
type Row struct {
	ID     int64
	Name   string
	Status state.Status
	// HasData means the probe has already been checked: phones show the metrics.
	HasData bool
	Metrics
	Incidents string // "2 · 17 min"
	Cert      Term
	Domain    Term
}

// NewRow builds a row from the probe state, its settings and statistics.
func NewRow(l *i18n.Locale, p state.ProbeView, info ProbeInfo, now time.Time) Row {
	return Row{ID: p.ProbeID, Name: p.Name, Status: p.Status, HasData: p.Status != state.Unknown || info.Stats.Month.Total > 0,
		Metrics: newMetrics(l, info), Incidents: incidentsCell(l, info),
		Cert: certTerm(l, p, info, now), Domain: domainTerm(l, info, now)}
}

// BuildStatus builds the monitoring page: blocks and probes in the order from the settings.
// Empty blocks are not shown.
func BuildStatus(l *i18n.Locale, blocks []config.BlockProbes, probes []state.ProbeView, row func(state.ProbeView) Row) StatusView {
	v := StatusView{Empty: len(probes) == 0, Summary: Summary(l, probes)}
	byID := make(map[int64]state.ProbeView, len(probes))
	for _, p := range probes {
		byID[p.ProbeID] = p
	}
	for _, b := range blocks {
		out := Block{Name: b.Name}
		for _, p := range b.Probes {
			if pv, ok := byID[p.ID]; ok {
				out.Rows = append(out.Rows, row(pv))
			}
		}
		if len(out.Rows) == 0 {
			continue
		}
		if out.Name == "" && len(v.Blocks) > 0 {
			out.Name = l.T(otherProbes)
		}
		v.Blocks = append(v.Blocks, out)
	}
	return v
}

// Summary is the line under the heading: "13 probes: 9 up, 2 need attention, 1 paused, 1 not checked yet".
// Zero parts are not shown.
func Summary(l *i18n.Locale, probes []state.ProbeView) string {
	if len(probes) == 0 {
		return l.T("No probes yet")
	}
	var up, attention, paused, unknown int
	for _, p := range probes {
		switch p.Status {
		case state.Up:
			up++
		case state.Down, state.Degraded:
			attention++
		case state.Paused:
			paused++
		default:
			unknown++
		}
	}
	var parts []string
	if up > 0 {
		parts = append(parts, l.N("{n} up", "{n} up", up))
	}
	if attention > 0 {
		parts = append(parts, l.N("{n} needs attention", "{n} need attention", attention))
	}
	if paused > 0 {
		parts = append(parts, l.N("{n} paused", "{n} paused", paused))
	}
	if unknown > 0 {
		parts = append(parts, l.N("{n} not checked yet", "{n} not checked yet", unknown))
	}
	return l.N("{n} probe: {statuses}", "{n} probes: {statuses}", len(probes), "statuses", l.List(parts))
}

// FormatLatency formats a latency: "38 ms", "1.9 s", "12 s".
func FormatLatency(l *i18n.Locale, d time.Duration) string {
	ms := d.Milliseconds()
	switch {
	case ms < 1000:
		return l.T("{n} ms", "n", ms)
	case ms < 10000:
		s := strconv.FormatFloat(float64(ms)/1000, 'f', 1, 64)
		return l.T("{n} s", "n", l.Number(strings.TrimSuffix(s, ".0")))
	}
	return l.T("{n} s", "n", (ms+500)/1000)
}

// Status is the monitoring page.
func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	v := BuildStatus(h.loc(), h.Config.Get().ProbesByBlock(), h.Tracker.All(), func(p state.ProbeView) Row { return h.row(r.Context(), p) })
	v.CertDays, v.DomainDays = config.DefaultCertWarnDays, h.Config.Get().Settings.DomainWarn()
	v.Banners = h.banners(r.Context())
	h.Render.Render(w, r, http.StatusOK, "status", "status", v)
}

// ProbeRow is the fragment of a single monitoring row.
func (h *Handler) ProbeRow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p, ok := h.Tracker.Get(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	html, err := h.Render.Fragment(r, "status", "probe-row", h.row(r.Context(), p))
	if err != nil {
		http.Error(w, h.loc().T("Internal error"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(html))
}
