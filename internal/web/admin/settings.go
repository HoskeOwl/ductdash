package admin

import (
	"context"
	_ "embed"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/store"
)

const pageSettings = "admin/settings"

//go:embed zones.txt
var zonesFile string

// zones are the IANA time zones for the list.
var zones = strings.Fields(zonesFile)

// SettingsView is the "Settings" page.
type SettingsView struct {
	Notice   *Notice
	Form     *Form
	Zones    []string
	HostZone string
	Size     string
	Estimate EstimateView
	Password *Form
	// ViewPassword is the form of the password for viewing.
	ViewPassword *Form
	// Languages are the site languages, DefaultLanguage is the one shown until a language is selected.
	Languages       []i18n.Option
	DefaultLanguage string
	HasPass         bool
	HasViewPass     bool
	MaxRaw          int
	MinLong         int
	MaxLong         int
}

// EstimateView is the database size estimate.
type EstimateView struct{ Size, Note string }

func settingsValues(st config.Settings) *Form {
	f := newForm("title", st.Title, "timezone", st.Timezone, "theme", st.EffectiveTheme(), "language", st.Language,
		"interval", strconv.Itoa(st.Interval()), "domain_days", strconv.Itoa(st.DomainWarn()),
		"raw", strconv.Itoa(st.RawDays()), "hourly", strconv.Itoa(st.HourlyDays()), "incidents", strconv.Itoa(st.IncidentsDays()))
	if !st.DomainCheckOff {
		f.Values.Set("domain_check", "1")
	}
	return f
}

func (h *Handler) settingsView(f, pass, view *Form) SettingsView {
	s, l := h.Config.Get(), h.loc()
	if f == nil {
		f = settingsValues(s.Settings)
	}
	if pass == nil {
		pass = newForm()
	}
	if view == nil {
		view = newForm()
	}
	v := SettingsView{Form: f, Password: pass, ViewPassword: view, Zones: zones, HostZone: config.HostLocation().String(), Size: megabytes(l, float64(h.Store.Size())),
		Languages: h.Locales.Options(), DefaultLanguage: h.Locales.DefaultName(),
		HasPass: s.Settings.PasswordHash != "", HasViewPass: s.Settings.ViewPasswordHash != "", MaxRaw: config.MaxRawDays, MinLong: config.MinLongDays, MaxLong: config.MaxLongDays}
	if tz := f.Get("timezone"); tz != "" && !slices.Contains(zones, tz) {
		v.Zones = append([]string{tz}, zones...) // an old time zone name from YAML
	}
	v.Estimate = estimateFromForm(l, s, f)
	return v
}

func (h *Handler) settingsPage(w http.ResponseWriter, r *http.Request) {
	v, l := h.settingsView(nil, nil, nil), h.loc()
	switch r.URL.Query().Get("done") {
	case "saved":
		v.Notice = &Notice{Kind: "up", Title: l.T("Settings saved.")}
	case "password":
		v.Notice = &Notice{Kind: "up", Title: l.T("Password saved."), Text: l.T("Other devices need to sign in again.")}
	case "nopassword":
		v.Notice = &Notice{Kind: "degraded", Title: l.T("Password removed."), Text: l.T("Anyone on your home network can now open the admin panel.")}
	case "viewpassword":
		v.Notice = &Notice{Kind: "up", Title: l.T("Password saved."), Text: l.T("The homepage and monitoring now ask for a password.")}
	case "noviewpassword":
		v.Notice = &Notice{Kind: "degraded", Title: l.T("Password removed."), Text: l.T("Anyone on your home network can now open the homepage and monitoring.")}
	}
	h.Render.Render(w, r, http.StatusOK, pageSettings, "admin/settings", v)
}

var settingsFields = map[string]label{
	"dashboard.title": {"title", i18n.K("title")}, "dashboard.theme": {"theme", i18n.K("theme")}, "dashboard.timezone": {"timezone", i18n.K("time zone")},
	"dashboard.language": {"language", i18n.K("language")},
	"default_interval":   {"interval", i18n.K("probe interval")}, "domain_warn": {"domain_days", i18n.K("domain warning period")},
	"retention_raw": {"raw", i18n.K("check retention")}, "retention_hourly": {"hourly", i18n.K("summary retention")}, "retention_incidents": {"incidents", i18n.K("incident retention")},
	// The general interval has become shorter than the timeout of some probe.
	"timeout": {"interval", i18n.K("probe interval")},
}

func parseSettings(f *Form, st config.Settings) config.Settings {
	st.Title, st.Timezone, st.Theme = f.Get("title"), f.Get("timezone"), f.Get("theme")
	if f.Values.Has("language") {
		st.Language = f.Get("language")
	}
	st.DefaultIntervalS = f.intField(settingsFields["default_interval"], config.MinIntervalS, config.MaxIntervalS, -1)
	st.DomainWarnDays = f.intField(settingsFields["domain_warn"], 1, 365, -1)
	st.DomainCheckOff = !f.On("domain_check")
	st.RetentionRawDays = f.intField(settingsFields["retention_raw"], 1, config.MaxRawDays, -1)
	st.RetentionHourlyDays = f.intField(settingsFields["retention_hourly"], config.MinLongDays, config.MaxLongDays, -1)
	st.RetentionIncidentsDays = f.intField(settingsFields["retention_incidents"], config.MinLongDays, config.MaxLongDays, -1)
	if f.OK() && st.RetentionHourlyDays < st.RetentionRawDays {
		f.Fail("hourly", "summary retention", "Must be at least the retention of all checks: {n}", "n", st.RetentionRawDays)
	}
	return st
}

func (h *Handler) settingsSave(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	cur := h.Config.Get()
	next := parseSettings(f, cur.Settings)
	if next.Language != "" && h.Locales.Find(next.Language) != next.Language {
		f.Fail("language", "language", "This language is not available. Choose another one")
	}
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
					f.Errors[i].Msg = f.l.T("Some probes have a timeout longer than this interval")
				}
			}
		}
	}
	if !f.OK() {
		h.invalid(w, r, pageSettings, "admin/settings", h.settingsView(f, nil, nil))
		return
	}

	// Shortening a retention period deletes data: first we show how many rows will go.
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
		adm, view := s.Settings.PasswordHash, s.Settings.ViewPasswordHash
		s.Settings = next
		s.Settings.PasswordHash, s.Settings.ViewPasswordHash = adm, view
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
	l := h.loc()
	var parts []string
	days := func(n int) string { return l.N("older|{n} day", "older|{n} days", n) }
	if n := old.Results; n > 0 {
		parts = append(parts, l.N("{n} check older than {days}", "{n} checks older than {days}", int(n), "n", l.Grouped(n), "days", days(next.RawDays())))
	}
	if n := old.Hourly; n > 0 {
		parts = append(parts, l.N("{n} hourly summary older than {days}", "{n} hourly summaries older than {days}", int(n), "n", l.Grouped(n), "days", days(next.HourlyDays())))
	}
	if n := old.Incidents; n > 0 {
		parts = append(parts, l.N("{n} incident older than {days}", "{n} incidents older than {days}", int(n), "n", l.Grouped(n), "days", days(next.IncidentsDays())))
	}
	list := parts[len(parts)-1]
	if n := len(parts) - 1; n > 0 {
		list = l.T("{items} and {last}", "items", l.List(parts[:n]), "last", list)
	}
	c := Confirm{Title: l.T("Delete old data?"), Text: l.T("This will delete {items}. This cannot be undone.", "items", list),
		Action: "/admin/settings", Button: l.T("Save and delete"), Back: "/admin/settings"}
	f.Values.Set("confirm", "1")
	for _, k := range []string{"title", "timezone", "theme", "language", "interval", "domain_days", "domain_check", "raw", "hourly", "incidents", "confirm"} {
		if f.Values.Has(k) {
			c.Hidden = append(c.Hidden, HiddenField{k, f.Get(k)})
		}
	}
	h.confirmOver(w, r, "admin/settings", c)
}

// Approximate size of database rows in bytes: from and to.
const (
	rawLo, rawHi   = 31, 41
	hourLo, hourHi = 57, 76
)

func estimateFromForm(l *i18n.Locale, s *config.Snapshot, f *Form) EstimateView {
	tmp := &Form{Values: f.Values}
	st := parseSettings(tmp, s.Settings)
	if !tmp.OK() {
		return EstimateView{Size: "—", Note: l.T("The estimate will appear once the periods and the interval are valid.")}
	}
	return estimate(l, s, st)
}

// estimate computes the database size for the new retention periods: number of probes × frequency × days.
func estimate(l *i18n.Locale, s *config.Snapshot, st config.Settings) EstimateView {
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
		return EstimateView{Size: l.T("less than 1 MB"), Note: l.T("There are no active probes.")}
	}
	raw, hour := perDay*float64(st.RawDays()), float64(n*24*st.HourlyDays())
	e := EstimateView{Size: sizeRange(l, raw*rawLo+hour*hourLo, raw*rawHi+hour*hourHi)}
	switch {
	case mixed:
		e.Note = l.N("Estimate for {n} probe based on their intervals.", "Estimate for {n} probes based on their intervals.", n)
	case common == 60:
		e.Note = l.N("Estimate for {n} probe checked once a minute.", "Estimate for {n} probes checked once a minute.", n)
	default:
		e.Note = l.N("Estimate for {n} probe checked every {sec} s.", "Estimate for {n} probes checked every {sec} s.", n, "sec", common)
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

func sizeRange(l *i18n.Locale, lo, hi float64) string {
	if hi >= 1000*mb {
		g := func(v float64) string { return decimal(math.Round(v/(1<<30)*10) / 10) }
		return l.T("{n} GB", "n", l.Number(g(lo))+"–"+l.Number(g(hi)))
	}
	a, b := round(lo/mb), round(hi/mb)
	switch {
	case b < 1:
		return l.T("less than 1 MB")
	case a == b:
		return l.T("about {n} MB", "n", decimal(b))
	}
	return l.T("{n} MB", "n", decimal(a)+"–"+decimal(b))
}

func megabytes(l *i18n.Locale, v float64) string {
	switch {
	case v < mb:
		return l.T("less than 1 MB")
	case v >= 1000*mb:
		return l.T("{n} GB", "n", l.Number(decimal(math.Round(v/(1<<30)*10)/10)))
	}
	return l.T("{n} MB", "n", decimal(math.Round(v/mb)))
}

func (h *Handler) settingsEstimate(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.fragment(w, r, pageSettings, "estimate", estimateFromForm(h.loc(), h.Config.Get(), f))
}

// newPassword reads a new password from the fields name and name+"2" and returns its hash.
// other is the hash of the second password: if they were the same, the login could not tell them apart.
func newPassword(f *Form, name, other string) (string, error) {
	p1, p2 := f.Values.Get(name), f.Values.Get(name+"2")
	switch {
	case utf8.RuneCountInString(p1) < MinPassword:
		f.Fail(name, "password", "Must be at least {n} characters", "n", MinPassword)
	case len(p1) > 1024:
		f.Fail(name, "password", "The password is too long")
	case p1 != p2:
		f.Fail(name+"2", "repeat password", "The passwords do not match")
	case other != "" && CheckPassword(other, p1):
		f.Fail(name, "password", "The viewing password and the admin password must be different")
	}
	if !f.OK() {
		return "", nil
	}
	return HashPassword(p1)
}

func (h *Handler) passwordSave(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.passwords.Lock()
	defer h.passwords.Unlock()
	view := h.Config.Get().Settings.ViewPasswordHash
	hash, done := "", "nopassword"
	if f.Get("action") != "remove" {
		done = "password"
		if hash, err = newPassword(f, "password", view); err != nil {
			h.fail(w, r, err)
			return
		}
	} else if view != "" {
		// Without an admin password everyone is an admin, and the viewing password would protect nothing.
		f.Fail("password", "password", "To remove this password, remove the viewing password first.")
	}
	if !f.OK() {
		f.Values = nil
		h.invalid(w, r, pageSettings, "admin/settings", h.settingsView(nil, f, nil))
		return
	}
	if err := h.setPassword(r.Context(), h.Store.SetPassword, hash); err != nil {
		h.fail(w, r, err)
		return
	}
	// Changing the password closes all logins except the current one.
	h.admins.clear()
	if hash != "" {
		startSession(w, r, &h.admins)
	}
	h.Tracker.ReloadPages()
	seeOther(w, r, "/admin/settings?done="+done)
}

func (h *Handler) viewPasswordSave(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.passwords.Lock()
	defer h.passwords.Unlock()
	hash, done := "", "noviewpassword"
	if f.Get("action") != "remove" {
		done = "viewpassword"
		if adm := h.Config.Get().Settings.PasswordHash; adm == "" {
			f.Fail("view_password", "password", "To protect viewing, set the admin password first.")
		} else if hash, err = newPassword(f, "view_password", adm); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if !f.OK() {
		f.Values = nil
		h.invalid(w, r, pageSettings, "admin/settings", h.settingsView(nil, nil, f))
		return
	}
	if err := h.setPassword(r.Context(), h.Store.SetViewPassword, hash); err != nil {
		h.fail(w, r, err)
		return
	}
	h.viewers.clear()
	h.Tracker.ReloadPages() // pages that are open without a login go to the sign-in page
	seeOther(w, r, "/admin/settings?done="+done)
}

func (h *Handler) setPassword(ctx context.Context, set func(context.Context, string) error, hash string) error {
	if err := set(ctx, hash); err != nil {
		return err
	}
	return h.Config.Reload(context.WithoutCancel(ctx))
}
