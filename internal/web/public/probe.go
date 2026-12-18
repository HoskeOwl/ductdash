package public

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/dashboard"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

const (
	// shortChecks — сколько проверок видно без «Показать все».
	shortChecks = 10
	// maxIncidents — сколько инцидентов перечислять на странице пробы.
	maxIncidents = 10
	// liveTarget — id обновляемой части страницы: на запрос с ним приходит только она.
	liveTarget = "probe-live"
)

// ProbeView — страница пробы.
type ProbeView struct {
	ID     int64
	Name   string
	Kind   string // HTTP, gRPC
	Target string
	Status state.Status
	Paused bool
	Metrics
	BarsTitle string // «Last 50 checks»
	BarsLabel string // то же, что показывают полоски, словами
	Bars      []state.Status
	From, To  string
	Checks    []CheckRow
	More      int  // сколько всего проверок, если показаны не все
	All       bool // показаны все
	Incidents []IncidentRow
	Summary   string // «Last 30 days: 2 incidents, 17 minutes of downtime, longest 14 minutes.»
	Facts     []Fact
}

// CheckRow — одна проверка.
type CheckRow struct {
	Time    string
	Status  state.Status // UP, DEGRADED или DOWN: цвет и значок плашки
	Word    string
	Code    string
	Latency string
	Error   string
	Note    string // для телефона: «200, 41 ms» или причина неудачи
}

// IncidentRow — инцидент в списке.
type IncidentRow struct {
	Title, Text, Duration string
	Open                  bool
	Status                state.Status
}

// Fact — строка «Настройки пробы».
type Fact struct {
	Name string
	Term
}

// Probe — страница пробы.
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
	v := BuildProbe(p, in, h.Tracker.Recent(id), incidents, r.URL.Query().Get("all") != "", now)
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == liveTarget {
		html, err := h.Render.Fragment(r, "probe", "probe-refresh", v)
		if err != nil {
			h.Log.ErrorContext(r.Context(), "probe page", "id", id, "err", err)
			http.Error(w, "Internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(html))
		return
	}
	h.Render.Render(w, r, http.StatusOK, "probe", "status", v)
}

// BuildProbe собирает страницу пробы. recent — последние проверки, старые сначала.
func BuildProbe(p state.ProbeView, in ProbeInfo, recent []probe.Result, incidents []store.ProbeIncident, all bool, now time.Time) ProbeView {
	loc := in.Settings.Location()
	v := ProbeView{ID: p.ProbeID, Name: p.Name, Kind: "HTTP", Target: in.Probe.Target, Status: p.Status, Paused: in.Probe.Paused,
		Metrics: newMetrics(in), All: all, Summary: incidentsSummary(in), Facts: facts(p, in, now)}
	if in.Probe.Type == config.ProbeGRPC {
		v.Kind = "gRPC"
	}
	v.bars(recent, now, loc)
	for i := len(recent) - 1; i >= 0; i-- {
		if !all && len(v.Checks) == shortChecks {
			v.More = len(recent)
			break
		}
		v.Checks = append(v.Checks, checkRow(recent[i], now, loc))
	}
	for _, x := range incidents {
		v.Incidents = append(v.Incidents, incidentRow(x, now, loc))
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

func (v *ProbeView) bars(recent []probe.Result, now time.Time, loc *time.Location) {
	n := len(recent)
	if n == 0 {
		v.BarsTitle = "Recent checks"
		return
	}
	v.BarsTitle = fmt.Sprintf("Last %d %s", n, Plural(n, "check", "checks"))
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
	v.BarsLabel = fmt.Sprintf("Successful: %d, of which slow: %d. Failed: %d", ok, slow, n-ok)
	v.From, v.To = moment(recent[0].At, now, loc, "15:04"), moment(recent[n-1].At, now, loc, "15:04")
}

// moment — время, а для другого дня ещё и дата: «17 Dec 14:29».
func moment(t, now time.Time, loc *time.Location, layout string) string {
	t = t.In(loc)
	if t.Format(time.DateOnly) != now.In(loc).Format(time.DateOnly) {
		layout = "2 Jan " + layout
	}
	return t.Format(layout)
}

func checkRow(r probe.Result, now time.Time, loc *time.Location) CheckRow {
	c := CheckRow{Time: moment(r.At, now, loc, time.TimeOnly), Status: resultStatus(r), Word: "Success", Code: r.Code,
		Latency: FormatLatency(r.Latency), Error: dash}
	switch c.Status {
	case state.Down:
		c.Word = "Failure"
	case state.Degraded:
		c.Word = "Slow"
	}
	if c.Code == "" {
		c.Code = dash
	}
	c.Note = c.Code + ", " + c.Latency
	if r.Err != "" {
		c.Error = capitalize(r.Err)
		c.Note = c.Error
	}
	return c
}

func incidentRow(x store.ProbeIncident, now time.Time, loc *time.Location) IncidentRow {
	t, today := x.StartedAt.In(loc), now.In(loc)
	day := dashboard.FormatDay(t)
	if t.Format(time.DateOnly) == today.Format(time.DateOnly) {
		day = "Today"
	}
	row := IncidentRow{Title: day + ", " + t.Format("15:04"), Status: state.Down, Open: x.EndedAt == nil}
	if x.Kind == store.IncidentDegraded {
		row.Status = state.Degraded
	}
	var text []string
	if x.Cause != "" {
		text = append(text, capitalize(x.Cause))
	}
	if len(x.Groups) > 0 {
		text = append(text, "Notified: "+strings.Join(x.Groups, ", "))
	}
	row.Text = strings.Join(text, ". ")
	end := now
	if x.EndedAt != nil {
		end = *x.EndedAt
	}
	row.Duration = alert.HumanDuration(end.Sub(x.StartedAt))
	if row.Open {
		row.Duration = "Ongoing, " + row.Duration
	}
	return row
}

func incidentsSummary(in ProbeInfo) string {
	i := in.Stats.Incidents
	switch {
	case !hasIncidents(in):
		return ""
	case i.Count == 0:
		return "No outages in the last 30 days."
	}
	s := fmt.Sprintf("Last 30 days: %d %s, %s of downtime", i.Count, Plural(i.Count, "incident", "incidents"), lasted(i.Total))
	if i.Count > 1 {
		s += ", longest " + lasted(i.Longest)
	}
	return s + "."
}

// lasted — «17 minutes», «1 hour 5 minutes», «2 days 4 hours».
func lasted(d time.Duration) string {
	m := int(d / time.Minute)
	part := func(n int, one, many string) string {
		if n == 0 {
			return ""
		}
		return fmt.Sprintf(" %d %s", n, Plural(n, one, many))
	}
	var s string
	switch {
	case m < 1:
		return "less than a minute"
	case m < 24*60:
		s = part(m/60, "hour", "hours") + part(m%60, "minute", "minutes")
	default:
		s = part(m/(24*60), "day", "days") + part(m/60%24, "hour", "hours")
	}
	return strings.TrimSpace(s)
}

func facts(p state.ProbeView, in ProbeInfo, now time.Time) []Fact {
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
		codes = "any"
	}
	failures := strconv.Itoa(in.Probe.FailThreshold)
	if in.Probe.FailThreshold > 1 {
		failures += " in a row"
	}
	timeout := strconv.FormatFloat(float64(in.Probe.TimeoutMS)/1000, 'f', -1, 64)
	out := []Fact{
		fact("Interval", fmt.Sprintf("%d s", int(snap.ProbeInterval(in.Probe)/time.Second))),
		fact("Timeout", timeout+" s"),
		fact("Success codes", codes),
		fact("Failures before down", failures),
	}
	if in.Probe.Type == config.ProbeGRPC {
		return out // у gRPC сроки не проверяются
	}
	return append(out, Fact{"Certificate", certTerm(p, in, now)}, Fact{"Domain", domainTerm(in, now)})
}
