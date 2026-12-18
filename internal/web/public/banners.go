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

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// AlertSource — открытые инциденты и неработающие каналы.
type AlertSource interface {
	OpenAlerts(ctx context.Context) ([]store.DownAlert, []store.ChannelAlert, error)
}

// Banner — баннер над таблицей проб.
type Banner struct {
	Kind     string // down или degraded: цвет и значок
	Title    string
	Text     string
	Link     string
	LinkText string
}

// BuildBanners собирает баннеры: сначала упавшие пробы, затем каналы, которые не доставляют сообщения.
func BuildBanners(snap *config.Snapshot, down []store.DownAlert, failed []store.ChannelAlert, now time.Time) []Banner {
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
		b := Banner{Kind: "down", Title: p.Name + " has been down for " + DownFor(now.Sub(d.StartedAt)) + ".",
			Link: fmt.Sprintf("/probes/%d", p.ID), LinkText: "Open probe"}
		fails := failsInRow(p.FailThreshold)
		if d.Cause != "" {
			b.Text = capitalize(d.Cause) + ", " + fails + "."
		} else {
			b.Text = capitalize(fails) + "."
		}
		switch {
		case d.NotifiedAt != nil:
			b.Text += " Notifications sent " + At(*d.NotifiedAt, now, loc) + "."
		case d.DeferredUntil != nil:
			b.Text += " Quiet hours, a digest will be sent " + At(*d.DeferredUntil, now, loc) + "."
		}
		out = append(out, b)
	}
	for _, c := range failed {
		b := Banner{Kind: "degraded", Title: undelivered(c.Queued + c.Dropped), Link: "/admin", LinkText: "Details"}
		b.Text = "Channel “" + c.Channel + "”"
		if c.Queued > 0 && c.NextAt != nil {
			b.Text += ": next attempt " + At(*c.NextAt, now, loc)
		} else {
			b.Text += " is not working, the failure started " + At(c.Since, now, loc)
		}
		b.Text += "."
		if c.Dropped > 0 {
			b.Text += fmt.Sprintf(" Dropped after a day of attempts: %d.", c.Dropped)
		}
		out = append(out, b)
	}
	return out
}

func undelivered(n int) string {
	if n == 1 {
		return "One notification was not delivered."
	}
	return fmt.Sprintf("%d notifications were not delivered.", n)
}

// failsInRow — «three failures in a row».
func failsInRow(n int) string {
	if n <= 1 {
		return "one failure"
	}
	num := fmt.Sprint(n)
	if words := []string{"two", "three", "four", "five"}; n-2 < len(words) {
		num = words[n-2]
	}
	return num + " failures in a row"
}

// DownFor — «3 minutes», «2 hours», «5 days».
func DownFor(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return "less than a minute"
	case m < 60:
		return fmt.Sprintf("%d %s", m, Plural(m, "minute", "minutes"))
	case m < 48*60:
		return fmt.Sprintf("%d %s", m/60, Plural(m/60, "hour", "hours"))
	}
	days := m / (24 * 60)
	return fmt.Sprintf("%d %s", days, Plural(days, "day", "days"))
}

// At — «at 14:29», а для другого дня «on 17 Dec at 14:29».
func At(t, now time.Time, loc *time.Location) string {
	t = t.In(loc)
	if t.Format(time.DateOnly) == now.In(loc).Format(time.DateOnly) {
		return "at " + t.Format("15:04")
	}
	return "on " + t.Format("2 Jan") + " at " + t.Format("15:04")
}

func capitalize(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// banners читает баннеры из базы. Ошибка не ломает страницу: мониторинг виден и без них.
func (h *Handler) banners(ctx context.Context) []Banner {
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
	return BuildBanners(h.Config.Get(), down, failed, h.Now())
}

// bannersHTML рисует баннеры для SSE.
func (h *Handler) bannersHTML(r *http.Request) (string, error) {
	s, err := h.Render.Fragment(r, "status", "banners", h.banners(r.Context()))
	return strings.TrimSpace(s), err
}
