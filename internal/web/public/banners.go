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
		b := Banner{Kind: "down", Title: p.Name + " не отвечает " + DownFor(now.Sub(d.StartedAt)) + ".",
			Link: fmt.Sprintf("/probes/%d", p.ID), LinkText: "Открыть пробу"}
		fails := failsInRow(p.FailThreshold)
		if d.Cause != "" {
			b.Text = capitalize(d.Cause) + ", " + fails + "."
		} else {
			b.Text = capitalize(fails) + "."
		}
		switch {
		case d.NotifiedAt != nil:
			b.Text += " Уведомления ушли " + At(*d.NotifiedAt, now, loc) + "."
		case d.DeferredUntil != nil:
			b.Text += " Тихие часы, сводка придёт " + At(*d.DeferredUntil, now, loc) + "."
		}
		out = append(out, b)
	}
	for _, c := range failed {
		b := Banner{Kind: "degraded", Title: undelivered(c.Queued + c.Dropped), Link: "/admin", LinkText: "Подробнее"}
		b.Text = "Канал «" + c.Channel + "»"
		if c.Queued > 0 && c.NextAt != nil {
			b.Text += ", следующая попытка " + At(*c.NextAt, now, loc)
		} else {
			b.Text += " не работает, сбой начался " + At(c.Since, now, loc)
		}
		b.Text += "."
		if c.Dropped > 0 {
			b.Text += fmt.Sprintf(" Удалено после суток попыток: %d.", c.Dropped)
		}
		out = append(out, b)
	}
	return out
}

func undelivered(n int) string {
	if n == 1 {
		return "Одно уведомление не доставлено."
	}
	return fmt.Sprintf("%d %s.", n, Plural(n, "уведомление не доставлено", "уведомления не доставлены", "уведомлений не доставлено"))
}

// failsInRow — «три неудачи подряд».
func failsInRow(n int) string {
	if n <= 1 {
		return "одна неудача"
	}
	num := fmt.Sprint(n)
	if words := []string{"две", "три", "четыре", "пять"}; n-2 < len(words) {
		num = words[n-2]
	}
	return num + " " + Plural(n, "неудача", "неудачи", "неудач") + " подряд"
}

// DownFor — «3 минуты», «2 часа», «5 дней».
func DownFor(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return "меньше минуты"
	case m < 60:
		return fmt.Sprintf("%d %s", m, Plural(m, "минуту", "минуты", "минут"))
	case m < 48*60:
		return fmt.Sprintf("%d %s", m/60, Plural(m/60, "час", "часа", "часов"))
	}
	days := m / (24 * 60)
	return fmt.Sprintf("%d %s", days, Plural(days, "день", "дня", "дней"))
}

// At — «в 14:29», а для другого дня «17.12 в 14:29».
func At(t, now time.Time, loc *time.Location) string {
	t = t.In(loc)
	if t.Format("02.01.2006") == now.In(loc).Format("02.01.2006") {
		return t.Format("в 15:04")
	}
	return t.Format("02.01 в 15:04")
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
			h.Log.LogAttrs(ctx, slog.LevelError, "баннеры мониторинга", slog.Any("err", err))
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
