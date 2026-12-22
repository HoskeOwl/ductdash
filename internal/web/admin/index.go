package admin

import (
	"fmt"
	"net/http"
	"time"

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/web/public"
)

// recentLimit is how many recent notifications to show.
const recentLimit = 10

// IndexView is the admin panel overview.
type IndexView struct {
	Notices []Notice
	Metrics []Metric
	Recent  []RecentRow
}

// Metric is a figure with a link to a section.
type Metric struct {
	Link, Label string
	Value       int
}

// RecentRow is a row of the notification log.
type RecentRow struct {
	Time, Event, Channel string
	Kind, Word           string // result badge
}

var deliveryWords = map[string][2]string{
	store.DeliverySent: {"up", i18n.K("Delivered")}, store.DeliveryQueued: {"degraded", i18n.K("Queued")},
	store.DeliveryDeferred: {"unknown", i18n.K("Waiting for digest")}, store.DeliveryFailed: {"down", i18n.K("Not delivered")},
}

func (h *Handler) index(w http.ResponseWriter, r *http.Request) {
	s, l := h.Config.Get(), h.loc()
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
		{"/admin/cards", l.T("Cards"), s.CardCount()}, {"/admin/probes", l.T("Probes"), len(s.Probes)},
		{"/admin/notify/groups", l.T("Notification groups"), len(s.Groups)}, {"/admin/notify/channels", l.T("Channels"), len(s.Channels)},
	}}
	for _, c := range failed {
		v.Notices = append(v.Notices, channelNotice(l, c, now, loc))
	}
	for _, n := range recent {
		word := deliveryWords[n.Result]
		v.Recent = append(v.Recent, RecentRow{Time: when(l, n.At, now, loc), Event: eventText(l, n), Channel: n.Channel, Kind: word[0], Word: l.T(word[1])})
	}
	h.Render.Render(w, r, http.StatusOK, "admin/index", "admin/index", v)
}

func channelNotice(l *i18n.Locale, c store.ChannelAlert, now time.Time, loc *time.Location) Notice {
	n := c.Queued + c.Dropped
	out := Notice{Kind: "degraded", Link: fmt.Sprintf("/admin/notify/channels/%d", c.ID), Label: l.T("Open channel")}
	if n == 0 {
		out.Title = l.T("Channel “{name}” is not working.", "name", c.Channel)
	} else {
		out.Title = l.N("One message was not delivered.", "{n} messages were not delivered.", n)
	}
	if c.Error != "" {
		out.Text = l.T("{error}.", "error", upperFirst(sendError(l, c.Error)))
	}
	if c.Queued > 0 && c.NextAt != nil {
		out.Text += " " + l.T("Next attempt {when}.", "when", public.At(l, *c.NextAt, now, loc))
	}
	return out
}

// sendErrors are the send errors from package notify. The response of the service itself is shown as is.
var sendErrors = []string{i18n.K("environment variable {name} is not set"), i18n.K("the channel did not respond in time")}

func sendError(l *i18n.Locale, s string) string { return l.Match(s, sendErrors) }

// when formats a time as "14:31", or "2 December, 03:26" for another day.
func when(l *i18n.Locale, t, now time.Time, loc *time.Location) string {
	t, now = t.In(loc), now.In(loc)
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return l.List([]string{l.Day(t), t.Format("15:04")})
}

// eventText — «Vaultwarden is up again, was down for 14 min».
func eventText(l *i18n.Locale, n store.RecentNotification) string {
	switch n.Kind {
	case notify.KindDown:
		return l.T("{probe} went down", "probe", n.Probe)
	case notify.KindDegraded:
		return l.T("{probe} is responding slowly", "probe", n.Probe)
	}
	end := n.At
	if n.Incident.EndedAt != nil {
		end = *n.Incident.EndedAt
	}
	d := alert.HumanDuration(l, end.Sub(n.Incident.StartedAt))
	if n.Incident.Kind == store.IncidentDegraded {
		return l.T("{probe} is responding normally again, was slow for {duration}", "probe", n.Probe, "duration", d)
	}
	return l.T("{probe} is up again, was down for {duration}", "probe", n.Probe, "duration", d)
}
