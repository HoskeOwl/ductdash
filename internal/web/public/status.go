package public

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

// Tracker — текущее состояние проб.
type Tracker interface {
	All() []state.ProbeView
	Get(id int64) (state.ProbeView, bool)
	Recent(id int64) []probe.Result
	Attention() int
}

// StatusView — данные страницы мониторинга.
type StatusView struct {
	Summary string
	Banners []Banner
	Rows    []Row
	Empty   bool
	// CertDays и DomainDays — за сколько дней приходят предупреждения, для строки под таблицей.
	CertDays, DomainDays int
}

// Row — строка мониторинга. Один и тот же фрагмент для первой отрисовки и SSE.
type Row struct {
	ID     int64
	Name   string
	Status state.Status
	// HasData — проба уже проверялась: на телефоне показываются показатели.
	HasData bool
	Metrics
	Incidents string // «2 · 17 мин»
	Cert      Term
	Domain    Term
}

// statusOrder — порядок на /status из design.md: Недоступен, Медленно, Нет данных, На паузе, Работает.
var statusOrder = map[state.Status]int{state.Down: 0, state.Degraded: 1, state.Unknown: 2, state.Paused: 3, state.Up: 4}

// NewRow собирает строку из состояния пробы, её настроек и статистики.
func NewRow(p state.ProbeView, info ProbeInfo, now time.Time) Row {
	return Row{ID: p.ProbeID, Name: p.Name, Status: p.Status, HasData: p.Status != state.Unknown || info.Stats.Month.Total > 0,
		Metrics: newMetrics(info), Incidents: incidentsCell(info),
		Cert: certTerm(p, info, now), Domain: domainTerm(info, now)}
}

// BuildStatus собирает страницу мониторинга: сначала проблемные, внутри группы по алфавиту.
func BuildStatus(probes []state.ProbeView, row func(state.ProbeView) Row) StatusView {
	v := StatusView{Empty: len(probes) == 0, Summary: Summary(probes)}
	for _, p := range probes {
		v.Rows = append(v.Rows, row(p))
	}
	sort.SliceStable(v.Rows, func(i, j int) bool {
		a, b := v.Rows[i], v.Rows[j]
		if statusOrder[a.Status] != statusOrder[b.Status] {
			return statusOrder[a.Status] < statusOrder[b.Status]
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return v
}

// Summary — строка под заголовком: «13 probes: 9 up, 2 need attention, 1 paused, 1 not checked yet».
// Нулевые части не показываются.
func Summary(probes []state.ProbeView) string {
	if len(probes) == 0 {
		return "No probes yet"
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
		parts = append(parts, fmt.Sprintf("%d up", up))
	}
	if attention > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", attention, Plural(attention, "needs attention", "need attention")))
	}
	if paused > 0 {
		parts = append(parts, fmt.Sprintf("%d paused", paused))
	}
	if unknown > 0 {
		parts = append(parts, fmt.Sprintf("%d not checked yet", unknown))
	}
	n := len(probes)
	return fmt.Sprintf("%d %s: %s", n, Plural(n, "probe", "probes"), strings.Join(parts, ", "))
}

// Plural выбирает форму слова для числа: 1 probe, 2 probes.
func Plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// FormatLatency — время отклика: «38 ms», «1.9 s», «12 s».
func FormatLatency(d time.Duration) string {
	ms := d.Milliseconds()
	switch {
	case ms < 1000:
		return strconv.FormatInt(ms, 10) + " ms"
	case ms < 10000:
		s := strconv.FormatFloat(float64(ms)/1000, 'f', 1, 64)
		return strings.TrimSuffix(s, ".0") + " s"
	}
	return strconv.FormatInt((ms+500)/1000, 10) + " s"
}

// Status — страница мониторинга.
func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	v := BuildStatus(h.Tracker.All(), func(p state.ProbeView) Row { return h.row(r.Context(), p) })
	v.CertDays, v.DomainDays = config.DefaultCertWarnDays, h.Config.Get().Settings.DomainWarn()
	v.Banners = h.banners(r.Context())
	h.Render.Render(w, r, http.StatusOK, "status", "status", v)
}

// ProbeRow — фрагмент одной строки мониторинга.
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
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(html))
}
