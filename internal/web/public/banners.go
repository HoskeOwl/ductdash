package public

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// AlertSource provides open incidents and channels that do not work.
type AlertSource interface {
	OpenAlerts(ctx context.Context) ([]store.DownAlert, []store.ChannelAlert, error)
}

// adminLink is where a banner about undelivered notifications leads.
const adminLink = "/admin"

// Banner is a banner above the probe table.
type Banner struct {
	Kind     string // down or degraded: color and icon
	Title    string
	Text     string
	Link     string // empty if there is nothing to open with this login
	LinkText string
}

// BuildBanners builds the banners: first the probes that are down, then the channels that do not deliver messages.
func BuildBanners(l *i18n.Locale, snap *config.Snapshot, down []store.DownAlert, failed []store.ChannelAlert, now time.Time) []Banner {
	loc := snap.Settings.Location()
	probes := map[int64]config.Probe{}
	for _, p := range snap.Probes {
		probes[p.ID] = p
	}
	var out []Banner
	for _, d := range down {
		p, ok := probes[d.ProbeID]
		if !ok {
			continue
		}
		b := Banner{Kind: "down", Title: l.T("{probe} has been down for {duration}.", "probe", p.Name, "duration", DownFor(l, now.Sub(d.StartedAt))),
			Link: fmt.Sprintf("/probes/%d", p.ID), LinkText: l.T("Open probe")}
		fails := l.N("{n} failure", "{n} failures in a row", max(p.FailThreshold, 1), "n", l.Count(max(p.FailThreshold, 1)))
		if d.Cause != "" {
			b.Text = l.T("{cause}, {failures}.", "cause", capitalize(alert.CauseText(l, d.Cause)), "failures", fails)
		} else {
			b.Text = l.T("{failures}.", "failures", capitalize(fails))
		}
		switch {
		case d.NotifiedAt != nil:
			b.Text += " " + l.T("Notifications sent {when}.", "when", At(l, *d.NotifiedAt, now, loc))
		case d.DeferredUntil != nil:
			b.Text += " " + l.T("Quiet hours, a digest will be sent {when}.", "when", At(l, *d.DeferredUntil, now, loc))
		}
		out = append(out, b)
	}
	for _, c := range failed {
		b := Banner{Kind: "degraded", Title: undelivered(l, c.Queued+c.Dropped), Link: adminLink, LinkText: l.T("Details")}
		if c.Queued > 0 && c.NextAt != nil {
			b.Text = l.T("Channel “{channel}”: next attempt {when}.", "channel", c.Channel, "when", At(l, *c.NextAt, now, loc))
		} else {
			b.Text = l.T("Channel “{channel}” is not working, the failure started {when}.", "channel", c.Channel, "when", At(l, c.Since, now, loc))
		}
		if c.Dropped > 0 {
			b.Text += " " + l.T("Dropped after a day of attempts: {n}.", "n", c.Dropped)
		}
		out = append(out, b)
	}
	return out
}

func undelivered(l *i18n.Locale, n int) string {
	return l.N("One notification was not delivered.", "{n} notifications were not delivered.", n)
}

// DownFor is how long the probe has not responded: "3 minutes", "2 hours", "5 days".
func DownFor(l *i18n.Locale, d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return l.T("for|less than a minute")
	case m < 60:
		return l.N("for|{n} minute", "for|{n} minutes", m)
	case m < 48*60:
		return l.N("for|{n} hour", "for|{n} hours", m/60)
	}
	return l.N("for|{n} day", "for|{n} days", m/(24*60))
}

// At formats a time as "at 14:29", or "on 17 Dec at 14:29" for another day.
func At(l *i18n.Locale, t, now time.Time, loc *time.Location) string {
	t = t.In(loc)
	if t.Format(time.DateOnly) == now.In(loc).Format(time.DateOnly) {
		return l.T("at {time}", "time", t.Format("15:04"))
	}
	return l.T("on {date} at {time}", "date", l.ShortDay(t), "time", t.Format("15:04"))
}

func capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// banners reads the banners from the database. An error does not break the page: monitoring is visible without them.
func (h *Handler) banners(r *http.Request) []Banner {
	ctx := r.Context()
	if h.Alerts == nil {
		return nil
	}
	down, failed, err := h.Alerts.OpenAlerts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			h.Log.LogAttrs(ctx, slog.LevelError, "monitoring banners", slog.Any("err", err))
		}
		return nil
	}
	out := BuildBanners(h.loc(), h.Config.Get(), down, failed, h.Now())
	if h.Access.ReadOnly(r) {
		for i := range out {
			if out[i].Link == adminLink {
				out[i].Link = ""
			}
		}
	}
	return out
}

// bannersHTML renders the banners for SSE.
func (h *Handler) bannersHTML(r *http.Request) (string, error) {
	s, err := h.Render.Fragment(r, "status", "banners", h.banners(r))
	return strings.TrimSpace(s), err
}
