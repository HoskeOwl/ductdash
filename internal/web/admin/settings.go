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
		v.Notice = &Notice{Kind: "up", Title: "Настройки сохранены."}
	case "password":
		v.Notice = &Notice{Kind: "up", Title: "Пароль сохранён.", Text: "На других устройствах нужно войти заново."}
	case "nopassword":
		v.Notice = &Notice{Kind: "degraded", Title: "Пароль убран.", Text: "Админку теперь откроет любой в домашней сети."}
	}
	h.Render.Render(w, r, http.StatusOK, pageSettings, "admin/settings", v)
}

var settingsFields = map[string]label{
	"dashboard.title": {"title", "заголовок"}, "dashboard.theme": {"theme", "тема"}, "dashboard.timezone": {"timezone", "часовой пояс"},
	"default_interval": {"interval", "интервал проб"}, "domain_warn": {"domain_days", "срок предупреждения о домене"},
	"retention_raw": {"raw", "срок проверок"}, "retention_hourly": {"hourly", "срок сводок"}, "retention_incidents": {"incidents", "срок инцидентов"},
	// Общий интервал стал короче таймаута какой-то пробы.
	"timeout": {"interval", "интервал проб"},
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
		f.Fail("hourly", "срок сводок", "Не меньше срока всех проверок: %d", st.RetentionRawDays)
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
					f.Errors[i].Msg = "Есть пробы, у которых таймаут больше этого интервала"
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
	if next.IncidentsDays() < cur.Settings.IncidentsDays() {
		cut.Incidents = now.AddDate(0, 0, -next.IncidentsDays())
	}
	results, incidents, err := h.Store.CountOlder(r.Context(), cut)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	purge := results+incidents > 0
	if purge && f.Get("confirm") != "1" {
		h.confirmPurge(w, r, f, next, results, incidents)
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
		h.Go(func(ctx context.Context) {
			if err := h.Store.Purge(ctx, cut); err != nil && ctx.Err() == nil {
				h.Log.Error("очистка после смены срока хранения", "err", err)
				return
			}
			h.Log.Info("старые данные удалены", "results", results, "incidents", incidents)
		})
	}
	seeOther(w, r, "/admin/settings?done=saved")
}

func (h *Handler) confirmPurge(w http.ResponseWriter, r *http.Request, f *Form, next config.Settings, results, incidents int64) {
	var parts []string
	if results > 0 {
		parts = append(parts, fmt.Sprintf("%s %s старше %s", thousands(results),
			public.Plural(int(results%100), "проверка", "проверки", "проверок"), days(next.RawDays())))
	}
	if incidents > 0 {
		parts = append(parts, fmt.Sprintf("%s %s старше %s", thousands(incidents),
			public.Plural(int(incidents%100), "инцидент", "инцидента", "инцидентов"), days(next.IncidentsDays())))
	}
	c := Confirm{Title: "Удалить старые данные?", Text: "Удалятся: " + strings.Join(parts, " и ") + ". Вернуть их нельзя.",
		Action: "/admin/settings", Button: "Сохранить и удалить", Back: "/admin/settings"}
	f.Values.Set("confirm", "1")
	for _, k := range []string{"title", "timezone", "theme", "interval", "domain_days", "domain_check", "raw", "hourly", "incidents", "confirm"} {
		if f.Values.Has(k) {
			c.Hidden = append(c.Hidden, HiddenField{k, f.Get(k)})
		}
	}
	if isHTMX(r) {
		// Форма осталась на месте с введёнными значениями, ответ открывается окном поверх неё.
		w.Header().Set("HX-Retarget", "#dialog")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Header().Set("HX-Push-Url", "false")
		h.fragment(w, r, "admin/confirm", "confirm", c)
		return
	}
	h.Render.Render(w, r, http.StatusOK, "admin/confirm", "admin/settings", c)
}

// days — «30 дней» в родительном падеже: «старше 1 дня».
func days(n int) string {
	return fmt.Sprintf("%d %s", n, public.Plural(n, "дня", "дней", "дней"))
}

// thousands разбивает число на разряды неразрывным пробелом.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "\u00a0" + s[i:]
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
		return EstimateView{Size: "—", Note: "Оценка появится, когда сроки и интервал будут верными."}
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
		return EstimateView{Size: "меньше 1 МБ", Note: "Активных проб нет."}
	}
	raw, hour := perDay*float64(st.RawDays()), float64(n*24*st.HourlyDays())
	e := EstimateView{Size: sizeRange(raw*rawLo+hour*hourLo, raw*rawHi+hour*hourHi),
		Note: fmt.Sprintf("Оценка для %d %s ", n, public.Plural(n, "пробы", "проб", "проб"))}
	switch {
	case mixed:
		e.Note += "с учётом их интервалов."
	case common == 60:
		e.Note += "раз в минуту."
	default:
		e.Note += fmt.Sprintf("раз в %d с.", common)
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
	unit, div := "МБ", float64(mb)
	if hi >= 1000*mb {
		g := func(v float64) string { return decimal(math.Round(v/(1<<30)*10) / 10) }
		return g(lo) + "–" + g(hi) + " ГБ"
	}
	a, b := round(lo/div), round(hi/div)
	switch {
	case b < 1:
		return "меньше 1 МБ"
	case a == b:
		return fmt.Sprintf("около %.0f %s", b, unit)
	}
	return fmt.Sprintf("%.0f–%.0f %s", a, b, unit)
}

func megabytes(v float64) string {
	switch {
	case v < mb:
		return "меньше 1 МБ"
	case v >= 1000*mb:
		return decimal(math.Round(v/(1<<30)*10)/10) + " ГБ"
	}
	return fmt.Sprintf("%.0f МБ", v/mb)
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
			f.Fail("password", "пароль", "Не короче %d символов", MinPassword)
		case len(p1) > 1024:
			f.Fail("password", "пароль", "Слишком длинный пароль")
		case p1 != p2:
			f.Fail("password2", "пароль ещё раз", "Пароли не совпадают")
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
