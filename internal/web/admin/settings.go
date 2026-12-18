package admin

import (
	"context"
	_ "embed"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/web/public"
)

const pageSettings = "admin/settings"

//go:embed zones.txt
var zonesFile string

// zones — часовые пояса IANA для списка.
var zones = strings.Fields(zonesFile)

// SettingsView — страница «Настройки».
type SettingsView struct {
	Notice   *Notice
	Form     *Form
	Zones    []string
	HostZone string
	Size     string
	Estimate EstimateView
	Password *Form
	HasPass  bool
	MaxRaw   int
	MinLong  int
	MaxLong  int
}

// EstimateView — оценка размера базы.
type EstimateView struct{ Size, Note string }

func settingsValues(st config.Settings) *Form {
	f := newForm("title", st.Title, "timezone", st.Timezone, "theme", st.EffectiveTheme(),
		"interval", strconv.Itoa(st.Interval()), "domain_days", strconv.Itoa(st.DomainWarn()),
		"raw", strconv.Itoa(st.RawDays()), "hourly", strconv.Itoa(st.HourlyDays()), "incidents", strconv.Itoa(st.IncidentsDays()))
	if !st.DomainCheckOff {
		f.Values.Set("domain_check", "1")
	}
	return f
}

func (h *Handler) settingsView(f, pass *Form) SettingsView {
	s := h.Config.Get()
	if f == nil {
		f = settingsValues(s.Settings)
	}
	if pass == nil {
		pass = newForm()
	}
	v := SettingsView{Form: f, Password: pass, Zones: zones, HostZone: config.HostLocation().String(), Size: megabytes(float64(h.Store.Size())),
		HasPass: s.Settings.PasswordHash != "", MaxRaw: config.MaxRawDays, MinLong: config.MinLongDays, MaxLong: config.MaxLongDays}
	if tz := f.Get("timezone"); tz != "" && !slices.Contains(zones, tz) {
		v.Zones = append([]string{tz}, zones...) // старое имя пояса из YAML
	}
	v.Estimate = estimateFromForm(s, f)
	return v
}

func (h *Handler) settingsPage(w http.ResponseWriter, r *http.Request) {
	v := h.settingsView(nil, nil)
	switch r.URL.Query().Get("done") {
	case "saved":
		v.Notice = &Notice{Kind: "up", Title: "Settings saved."}
	case "password":
		v.Notice = &Notice{Kind: "up", Title: "Password saved.", Text: "Other devices need to sign in again."}
	case "nopassword":
		v.Notice = &Notice{Kind: "degraded", Title: "Password removed.", Text: "Anyone on your home network can now open the admin panel."}
	}
	h.Render.Render(w, r, http.StatusOK, pageSettings, "admin/settings", v)
}

var settingsFields = map[string]label{
	"dashboard.title": {"title", "title"}, "dashboard.theme": {"theme", "theme"}, "dashboard.timezone": {"timezone", "time zone"},
	"default_interval": {"interval", "probe interval"}, "domain_warn": {"domain_days", "domain warning period"},
	"retention_raw": {"raw", "check retention"}, "retention_hourly": {"hourly", "summary retention"}, "retention_incidents": {"incidents", "incident retention"},
	// Общий интервал стал короче таймаута какой-то пробы.
	"timeout": {"interval", "probe interval"},
}

func parseSettings(f *Form, st config.Settings) config.Settings {
	st.Title, st.Timezone, st.Theme = f.Get("title"), f.Get("timezone"), f.Get("theme")
	st.DefaultIntervalS = f.intField(settingsFields["default_interval"], config.MinIntervalS, config.MaxIntervalS, -1)
	st.DomainWarnDays = f.intField(settingsFields["domain_warn"], 1, 365, -1)
	st.DomainCheckOff = !f.On("domain_check")
	st.RetentionRawDays = f.intField(settingsFields["retention_raw"], 1, config.MaxRawDays, -1)
	st.RetentionHourlyDays = f.intField(settingsFields["retention_hourly"], config.MinLongDays, config.MaxLongDays, -1)
	st.RetentionIncidentsDays = f.intField(settingsFields["retention_incidents"], config.MinLongDays, config.MaxLongDays, -1)
	if f.OK() && st.RetentionHourlyDays < st.RetentionRawDays {
		f.Fail("hourly", "summary retention", "Must be at least the retention of all checks: %d", st.RetentionRawDays)
	}
	return st
}

func (h *Handler) settingsSave(w http.ResponseWriter, r *http.Request) {
	f, err := readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	cur := h.Config.Get()
	next := parseSettings(f, cur.Settings)
	if f.OK() {
		probe := *cur
		probe.Settings = next
		if err := f.addValidation(config.Validate(&probe), settingsFields); err != nil {
			h.fail(w, r, err)
			return
		}
		if f.Err("interval") != "" {
			for i := range f.Errors {
				if f.Errors[i].Name == "interval" {
					f.Errors[i].Msg = "Some probes have a timeout longer than this interval"
				}
			}
		}
	}
	if !f.OK() {
		h.invalid(w, r, pageSettings, "admin/settings", h.settingsView(f, nil))
		return
	}

	// Уменьшение срока удаляет данные: сначала показываем, сколько строк уйдёт.
	var cut store.Cutoffs
	now := h.Clock.Now()
	if next.RawDays() < cur.Settings.RawDays() {
		cut.Results = now.AddDate(0, 0, -next.RawDays())
	}
	if next.HourlyDays() < cur.Settings.HourlyDays() {
		cut.Hourly = now.AddDate(0, 0, -next.HourlyDays())
	}
	if next.IncidentsDays() < cur.Settings.IncidentsDays() {
		cut.Incidents = now.AddDate(0, 0, -next.IncidentsDays())
	}
	old, err := h.Store.CountOlder(r.Context(), cut)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	purge := old != store.Counts{}
	if purge && f.Get("confirm") != "1" {
		h.confirmPurge(w, r, f, next, old)
		return
	}
	if _, err := h.update(r.Context(), func(s *config.Snapshot) error {
		hash := s.Settings.PasswordHash
		s.Settings = next
		s.Settings.PasswordHash = hash
		return nil
	}); err != nil {
		h.fail(w, r, err)
		return
	}
	if purge {
		h.Cleanup()
	}
	seeOther(w, r, "/admin/settings?done=saved")
}

func (h *Handler) confirmPurge(w http.ResponseWriter, r *http.Request, f *Form, next config.Settings, old store.Counts) {
	var parts []string
	add := func(n int64, one, many string, d int) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%s %s older than %s", thousands(n), public.Plural(int(n), one, many), days(d)))
		}
	}
	add(old.Results, "check", "checks", next.RawDays())
	add(old.Hourly, "hourly summary", "hourly summaries", next.HourlyDays())
	add(old.Incidents, "incident", "incidents", next.IncidentsDays())
	list := parts[len(parts)-1]
	if n := len(parts) - 1; n > 0 {
		list = strings.Join(parts[:n], ", ") + " and " + list
	}
	c := Confirm{Title: "Delete old data?", Text: "This will delete " + list + ". This cannot be undone.",
		Action: "/admin/settings", Button: "Save and delete", Back: "/admin/settings"}
	f.Values.Set("confirm", "1")
	for _, k := range []string{"title", "timezone", "theme", "interval", "domain_days", "domain_check", "raw", "hourly", "incidents", "confirm"} {
		if f.Values.Has(k) {
			c.Hidden = append(c.Hidden, HiddenField{k, f.Get(k)})
		}
	}
	h.confirmOver(w, r, "admin/settings", c)
}

// days — «30 days», «1 day».
func days(n int) string {
	return fmt.Sprintf("%d %s", n, public.Plural(n, "day", "days"))
}

// thousands разбивает число на разряды запятыми.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Примерный размер строк в базе, в байтах: от и до.
const (
	rawLo, rawHi   = 31, 41
	hourLo, hourHi = 57, 76
)

func estimateFromForm(s *config.Snapshot, f *Form) EstimateView {
	tmp := &Form{Values: f.Values}
	st := parseSettings(tmp, s.Settings)
	if !tmp.OK() {
		return EstimateView{Size: "—", Note: "The estimate will appear once the periods and the interval are valid."}
	}
	return estimate(s, st)
}

// estimate считает размер базы при новых сроках: число проб × частота × дни.
func estimate(s *config.Snapshot, st config.Settings) EstimateView {
	snap := *s
	snap.Settings = st
	var perDay float64
	n, common, mixed := 0, 0, false
	for _, p := range s.Probes {
		if p.Paused {
			continue
		}
		sec := int(snap.ProbeInterval(p) / time.Second)
		mixed = mixed || (n > 0 && sec != common)
		common = sec
		perDay += 86400 / float64(sec)
		n++
	}
	if n == 0 {
		return EstimateView{Size: "less than 1 MB", Note: "There are no active probes."}
	}
	raw, hour := perDay*float64(st.RawDays()), float64(n*24*st.HourlyDays())
	e := EstimateView{Size: sizeRange(raw*rawLo+hour*hourLo, raw*rawHi+hour*hourHi),
		Note: fmt.Sprintf("Estimate for %d %s ", n, public.Plural(n, "probe", "probes"))}
	switch {
	case mixed:
		e.Note += "based on their intervals."
	case common == 60:
		e.Note += "checked once a minute."
	default:
		e.Note += fmt.Sprintf("checked every %d s.", common)
	}
	return e
}

const mb = 1 << 20

func round(v float64) float64 {
	if v >= 10 {
		return math.Round(v/10) * 10
	}
	return math.Round(v)
}

func sizeRange(lo, hi float64) string {
	unit, div := "MB", float64(mb)
	if hi >= 1000*mb {
		g := func(v float64) string { return decimal(math.Round(v/(1<<30)*10) / 10) }
		return g(lo) + "–" + g(hi) + " GB"
	}
	a, b := round(lo/div), round(hi/div)
	switch {
	case b < 1:
		return "less than 1 MB"
	case a == b:
		return fmt.Sprintf("about %.0f %s", b, unit)
	}
	return fmt.Sprintf("%.0f–%.0f %s", a, b, unit)
}

func megabytes(v float64) string {
	switch {
	case v < mb:
		return "less than 1 MB"
	case v >= 1000*mb:
		return decimal(math.Round(v/(1<<30)*10)/10) + " GB"
	}
	return fmt.Sprintf("%.0f MB", v/mb)
}

func (h *Handler) settingsEstimate(w http.ResponseWriter, r *http.Request) {
	f, err := readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.fragment(w, r, pageSettings, "estimate", estimateFromForm(h.Config.Get(), f))
}

func (h *Handler) passwordSave(w http.ResponseWriter, r *http.Request) {
	f, err := readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	hash, done := "", "nopassword"
	if f.Get("action") != "remove" {
		p1, p2 := f.Values.Get("password"), f.Values.Get("password2")
		switch {
		case utf8.RuneCountInString(p1) < MinPassword:
			f.Fail("password", "password", "Must be at least %d characters", MinPassword)
		case len(p1) > 1024:
			f.Fail("password", "password", "The password is too long")
		case p1 != p2:
			f.Fail("password2", "repeat password", "The passwords do not match")
		}
		if !f.OK() {
			f.Values = nil
			h.invalid(w, r, pageSettings, "admin/settings", h.settingsView(nil, f))
			return
		}
		h.sessions.check.Lock()
		hash, err = HashPassword(p1)
		h.sessions.check.Unlock()
		if err != nil {
			h.fail(w, r, err)
			return
		}
		done = "password"
	}
	if err := h.Store.SetPassword(r.Context(), hash); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.Config.Reload(context.WithoutCancel(r.Context())); err != nil {
		h.fail(w, r, err)
		return
	}
	// Смена пароля закрывает все входы, кроме текущего.
	h.sessions.clear()
	if hash != "" {
		h.startSession(w, r)
	}
	seeOther(w, r, "/admin/settings?done="+done)
}
