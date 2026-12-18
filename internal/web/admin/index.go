package admin

import (
	"fmt"
	"net/http"
	"time"

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/dashboard"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/web/public"
)

// recentLimit — сколько последних уведомлений показывать.
const recentLimit = 10

// IndexView — обзор админки.
type IndexView struct {
	Notices []Notice
	Metrics []Metric
	Recent  []RecentRow
}

// Metric — показатель со ссылкой на раздел.
type Metric struct {
	Link, Label string
	Value       int
}

// RecentRow — строка журнала уведомлений.
type RecentRow struct {
	Time, Event, Channel string
	Kind, Word           string // плашка результата
}

var deliveryWords = map[string][2]string{
	store.DeliverySent: {"up", "Доставлено"}, store.DeliveryQueued: {"degraded", "В очереди"},
	store.DeliveryDeferred: {"unknown", "Ждёт сводки"}, store.DeliveryFailed: {"down", "Не доставлено"},
}

func (h *Handler) index(w http.ResponseWriter, r *http.Request) {
	s := h.Config.Get()
	now, loc := h.Clock.Now(), s.Settings.Location()
	_, failed, err := h.Store.OpenAlerts(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	recent, err := h.Store.RecentNotifications(r.Context(), recentLimit)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := IndexView{Metrics: []Metric{
		{"/admin/cards", "Карточки", s.CardCount()}, {"/admin/probes", "Пробы", len(s.Probes)},
		{"/admin/notify/groups", "Группы уведомлений", len(s.Groups)}, {"/admin/notify/channels", "Каналы", len(s.Channels)},
	}}
	for _, c := range failed {
		v.Notices = append(v.Notices, channelNotice(c, now, loc))
	}
	for _, n := range recent {
		word := deliveryWords[n.Result]
		v.Recent = append(v.Recent, RecentRow{Time: when(n.At, now, loc), Event: eventText(n), Channel: n.Channel, Kind: word[0], Word: word[1]})
	}
	h.Render.Render(w, r, http.StatusOK, "admin/index", "admin/index", v)
}

func channelNotice(c store.ChannelAlert, now time.Time, loc *time.Location) Notice {
	n := c.Queued + c.Dropped
	out := Notice{Kind: "degraded", Link: fmt.Sprintf("/admin/notify/channels/%d", c.ID), Label: "Открыть канал"}
	switch n {
	case 0:
		out.Title = "Канал «" + c.Channel + "» не работает."
	case 1:
		out.Title = "Одно сообщение не доставлено."
	default:
		out.Title = fmt.Sprintf("%d %s.", n, public.Plural(n, "сообщение не доставлено", "сообщения не доставлены", "сообщений не доставлено"))
	}
	if c.Error != "" {
		out.Text = upperFirst(c.Error) + "."
	}
	if c.Queued > 0 && c.NextAt != nil {
		out.Text += " Следующая попытка " + public.At(*c.NextAt, now, loc) + "."
	}
	return out
}

// when — «14:31», а для другого дня «2 декабря, 03:26».
func when(t, now time.Time, loc *time.Location) string {
	t, now = t.In(loc), now.In(loc)
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return dashboard.FormatDay(t) + ", " + t.Format("15:04")
}

// eventText — «Vaultwarden поднялся, лежал 14 мин».
func eventText(n store.RecentNotification) string {
	switch n.Kind {
	case notify.KindDown:
		return n.Probe + " упал"
	case notify.KindDegraded:
		return n.Probe + " отвечает медленно"
	}
	end := n.At
	if n.Incident.EndedAt != nil {
		end = *n.Incident.EndedAt
	}
	d := alert.HumanDuration(end.Sub(n.Incident.StartedAt))
	if n.Incident.Kind == store.IncidentDegraded {
		return n.Probe + " снова отвечает быстро, медлил " + d
	}
	return n.Probe + " поднялся, лежал " + d
}
