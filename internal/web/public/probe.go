package public

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

const (
	// shortChecks is how many checks are visible without "Show all".
	shortChecks = 10
	// maxIncidents is how many incidents to list on the probe page.
	maxIncidents = 10
	// liveTarget is the id of the updatable part of the page: a request with it gets only that part.
	liveTarget = "probe-live"
)

// ProbeView is the probe page.
type ProbeView struct {
	ID     int64
	Name   string
	Kind   string // HTTP, gRPC
	Target string
	Status state.Status
	Paused bool
	// ReadOnly hides the buttons that change the probe.
	ReadOnly bool
	Metrics
	BarsTitle string // «Last 50 checks»
	BarsLabel string // the same as the bars show, in words
	Bars      []state.Status
	From, To  string
	Checks    []CheckRow
	More      int  // the total number of checks if not all are shown
	All       bool // all are shown
	Incidents []IncidentRow
	Summary   string // «Last 30 days: 2 incidents, 17 minutes of downtime, longest 14 minutes.»
	Facts     []Fact
}

// CheckRow is a single check.
type CheckRow struct {
	Time    string
	Status  state.Status // UP, DEGRADED or DOWN: badge color and icon
	Word    string
	Code    string
	Latency string
	Error   string
	Note    string // for phones: "200, 41 ms" or the failure cause
}

// IncidentRow is an incident in the list.
type IncidentRow struct {
	Title, Text, Duration string
	Open                  bool
	Status                state.Status
}

// Fact is a row of "Probe settings".
type Fact struct {
	Name string
	Term
}

// Probe is the probe page.
func (h *Handler) Probe(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	p, ok := h.Tracker.Get(id)
	if err != nil || !ok {
		h.Render.Render(w, r, http.StatusNotFound, "notfound", "status", nil)
		return
	}
	now := h.Now()
	in := h.info(r.Context(), id)
	var incidents []store.ProbeIncident
	if h.Stats != nil {
		if incidents, err = h.Stats.ProbeIncidents(r.Context(), id, now.AddDate(0, 0, -30), maxIncidents); err != nil {
			h.Log.ErrorContext(r.Context(), "probe incidents", "id", id, "err", err)
		}
	}
	v := BuildProbe(h.loc(), p, in, h.Tracker.Recent(id), incidents, r.URL.Query().Get("all") != "", now)
	v.ReadOnly = h.Access.ReadOnly(r)
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == liveTarget {
		html, err := h.Render.Fragment(r, "probe", "probe-refresh", v)
		if err != nil {
			h.Log.ErrorContext(r.Context(), "probe page", "id", id, "err", err)
			http.Error(w, h.loc().T("Internal error"), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(html))
		return
	}
	h.Render.Render(w, r, http.StatusOK, "probe", "status", v)
}

// BuildProbe builds the probe page. recent holds the recent checks, oldest first.
func BuildProbe(l *i18n.Locale, p state.ProbeView, in ProbeInfo, recent []probe.Result, incidents []store.ProbeIncident, all bool, now time.Time) ProbeView {
	loc := in.Settings.Location()
	v := ProbeView{ID: p.ProbeID, Name: p.Name, Kind: "HTTP", Target: in.Probe.Target, Status: p.Status, Paused: in.Probe.Paused,
		Metrics: newMetrics(l, in), All: all, Summary: incidentsSummary(l, in), Facts: facts(l, p, in, now)}
	if in.Probe.Type == config.ProbeGRPC {
		v.Kind = "gRPC"
	}
	v.bars(l, recent, now, loc)
	for i := len(recent) - 1; i >= 0; i-- {
		if !all && len(v.Checks) == shortChecks {
			v.More = len(recent)
			break
		}
		v.Checks = append(v.Checks, checkRow(l, recent[i], now, loc))
	}
	for _, x := range incidents {
		v.Incidents = append(v.Incidents, incidentRow(l, x, now, loc))
	}
	return v
}

func resultStatus(r probe.Result) state.Status {
	switch {
	case !r.OK:
		return state.Down
	case r.Degraded:
		return state.Degraded
	}
	return state.Up
}

func (v *ProbeView) bars(l *i18n.Locale, recent []probe.Result, now time.Time, loc *time.Location) {
	n := len(recent)
	if n == 0 {
		v.BarsTitle = l.T("Recent checks")
		return
	}
	v.BarsTitle = l.N("Last {n} check", "Last {n} checks", n)
	var ok, slow int
	for _, r := range recent {
		s := resultStatus(r)
		v.Bars = append(v.Bars, s)
		if s != state.Down {
			ok++
		}
		if s == state.Degraded {
			slow++
		}
	}
	v.BarsLabel = l.T("Successful: {ok}, of which slow: {slow}. Failed: {failed}", "ok", ok, "slow", slow, "failed", n-ok)
	v.From, v.To = moment(l, recent[0].At, now, loc, "15:04"), moment(l, recent[n-1].At, now, loc, "15:04")
}

// moment is the time, and for another day the date as well: "17 Dec 14:29".
func moment(l *i18n.Locale, t, now time.Time, loc *time.Location, layout string) string {
	t = t.In(loc)
	if t.Format(time.DateOnly) != now.In(loc).Format(time.DateOnly) {
		return l.ShortDay(t) + " " + t.Format(layout)
	}
	return t.Format(layout)
}

func checkRow(l *i18n.Locale, r probe.Result, now time.Time, loc *time.Location) CheckRow {
	c := CheckRow{Time: moment(l, r.At, now, loc, time.TimeOnly), Status: resultStatus(r), Word: l.T("Success"), Code: r.Code,
		Latency: FormatLatency(l, r.Latency), Error: dash}
	switch c.Status {
	case state.Down:
		c.Word = l.T("Failure")
	case state.Degraded:
		c.Word = l.T("status|Slow")
	}
	if c.Code == "" {
		c.Code = dash
	}
	c.Note = l.List([]string{c.Code, c.Latency})
	if r.Err != "" {
		c.Error = capitalize(alert.CauseText(l, r.Err))
		c.Note = c.Error
	}
	return c
}

func incidentRow(l *i18n.Locale, x store.ProbeIncident, now time.Time, loc *time.Location) IncidentRow {
	t, today := x.StartedAt.In(loc), now.In(loc)
	day := l.Day(t)
	if t.Format(time.DateOnly) == today.Format(time.DateOnly) {
		day = l.T("Today")
	}
	row := IncidentRow{Title: l.List([]string{day, t.Format("15:04")}), Status: state.Down, Open: x.EndedAt == nil}
	if x.Kind == store.IncidentDegraded {
		row.Status = state.Degraded
	}
	var text []string
	if x.Cause != "" {
		text = append(text, capitalize(alert.CauseText(l, x.Cause)))
	}
	if len(x.Groups) > 0 {
		text = append(text, l.T("Notified: {groups}", "groups", l.List(x.Groups)))
	}
	row.Text = l.Sentences(text)
	end := now
	if x.EndedAt != nil {
		end = *x.EndedAt
	}
	row.Duration = alert.HumanDuration(l, end.Sub(x.StartedAt))
	if row.Open {
		row.Duration = l.T("Ongoing, {duration}", "duration", row.Duration)
	}
	return row
}

func incidentsSummary(l *i18n.Locale, in ProbeInfo) string {
	i := in.Stats.Incidents
	switch {
	case !hasIncidents(in):
		return ""
	case i.Count == 0:
		return l.T("No outages in the last 30 days.")
	}
	count := l.N("{n} incident", "{n} incidents", i.Count)
	if i.Count > 1 {
		return l.T("Last 30 days: {incidents}, {total} of downtime, longest {longest}.",
			"incidents", count, "total", lasted(l, i.Total), "longest", lasted(l, i.Longest))
	}
	return l.T("Last 30 days: {incidents}, {total} of downtime.", "incidents", count, "total", lasted(l, i.Total))
}

// lasted — «17 minutes», «1 hour 5 minutes», «2 days 4 hours».
func lasted(l *i18n.Locale, d time.Duration) string {
	m := int(d / time.Minute)
	days, hours, minutes := m/(24*60), m/60%24, m%60
	if m < 1 {
		return l.T("less than a minute")
	}
	var parts []string
	if days > 0 {
		parts = append(parts, l.N("{n} day", "{n} days", days))
	}
	if hours > 0 {
		parts = append(parts, l.N("{n} hour", "{n} hours", hours))
	}
	if minutes > 0 && days == 0 {
		parts = append(parts, l.N("{n} minute", "{n} minutes", minutes))
	}
	return strings.Join(parts, " ")
}

func facts(l *i18n.Locale, p state.ProbeView, in ProbeInfo, now time.Time) []Fact {
	fact := func(name, value string) Fact { return Fact{name, Term{Text: value}} }
	snap := config.Snapshot{Settings: in.Settings}
	codes := config.DefaultHTTPCodes
	switch {
	case in.Probe.HTTP != nil && in.Probe.HTTP.SuccessCodes != "":
		codes = in.Probe.HTTP.SuccessCodes
	case in.Probe.Type == config.ProbeGRPC:
		codes = config.DefaultGRPCCode
		if g := in.Probe.GRPC; g != nil && len(g.SuccessCodes) > 0 {
			codes = strings.Join(g.SuccessCodes, ", ")
		}
	}
	if strings.TrimSpace(codes) == probe.AnyCode {
		codes = l.T("codes|any")
	}
	failures := l.N("{n}", "{n} in a row", in.Probe.FailThreshold)
	timeout := strconv.FormatFloat(float64(in.Probe.TimeoutMS)/1000, 'f', -1, 64)
	out := []Fact{
		fact(l.T("Interval"), l.T("{n} s", "n", int(snap.ProbeInterval(in.Probe)/time.Second))),
		fact(l.T("Timeout"), l.T("{n} s", "n", l.Number(timeout))),
		fact(l.T("Success codes"), codes),
		fact(l.T("Failures before down"), failures),
	}
	if in.Probe.Type == config.ProbeGRPC {
		return out // gRPC probes have no expiry checks
	}
	return append(out, Fact{l.T("Certificate"), certTerm(l, p, in, now)}, Fact{l.T("Domain"), domainTerm(l, in, now)})
}
