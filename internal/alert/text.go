package alert

import (
	"fmt"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// maxDigestLines — сколько инцидентов перечислять в сводке.
const maxDigestLines = 25

// cause — причина неудачи для сообщения и баннера.
func cause(r probe.Result) string {
	if r.Err != "" {
		return r.Err
	}
	if r.Code != "" {
		return "код " + r.Code
	}
	return ""
}

func stamp(t time.Time, loc *time.Location) string { return t.In(loc).Format("02.01 15:04") }

// span — «с 17.12 14:29 до 14:41», дата второй границы нужна только в другой день.
func span(from, to time.Time, loc *time.Location) string {
	end := stamp(to, loc)
	if from.In(loc).Format("02.01") == to.In(loc).Format("02.01") {
		end = to.In(loc).Format("15:04")
	}
	return "с " + stamp(from, loc) + " до " + end
}

// HumanDuration — «меньше минуты», «12 мин», «3 ч 20 мин», «2 дн 4 ч».
func HumanDuration(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return "меньше минуты"
	case m < 60:
		return fmt.Sprintf("%d мин", m)
	case m < 24*60:
		return join(m/60, "ч", m%60, "мин")
	}
	h := m / 60
	return join(h/24, "дн", h%24, "ч")
}

func join(a int, au string, b int, bu string) string {
	if b == 0 {
		return fmt.Sprintf("%d %s", a, au)
	}
	return fmt.Sprintf("%d %s %d %s", a, au, b, bu)
}

func reason(c string) string {
	if c == "" {
		return ""
	}
	return " Причина: " + c + "."
}

func downText(name string, in store.Incident, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindDown, Title: name + " не отвечает",
		Text: "С " + stamp(in.StartedAt, loc) + "." + reason(in.Cause)}
}

func degradedText(name string, in store.Incident, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindDegraded, Title: name + " отвечает медленно",
		Text: "С " + stamp(in.StartedAt, loc) + ". " + in.Cause + "."}
}

// upText — восстановление. slow: проба поднялась, но отвечает медленно.
func upText(name string, in store.Incident, at time.Time, slow bool, loc *time.Location) notify.Message {
	m := notify.Message{Kind: notify.KindUp}
	d := HumanDuration(at.Sub(in.StartedAt))
	if in.Kind == store.IncidentDegraded {
		m.Title = name + " снова отвечает быстро"
		m.Text = "Медленно отвечал " + d + ": " + span(in.StartedAt, at, loc) + "."
		return m
	}
	m.Title = name + " снова работает"
	if slow {
		m.Title += ", но отвечает медленно"
	}
	m.Text = "Простой " + d + ": " + span(in.StartedAt, at, loc) + "."
	return m
}

func reminderText(name string, in store.Incident, now time.Time, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindReminder, Title: name + " всё ещё лежит, " + HumanDuration(now.Sub(in.StartedAt)),
		Text: "С " + stamp(in.StartedAt, loc) + "." + reason(in.Cause)}
}

// digestText — сводка за тихие часы: по строке на инцидент, сначала те, что ещё продолжаются.
func digestText(events []store.DeferredEvent, now time.Time, loc *time.Location) notify.Message {
	var open, closed []string
	seen := map[int64]bool{}
	for _, e := range events {
		in := e.Incident
		if seen[in.ID] {
			continue
		}
		seen[in.ID] = true
		slow := in.Kind == store.IncidentDegraded
		switch {
		case in.EndedAt == nil && slow:
			open = append(open, fmt.Sprintf("%s отвечает медленно %s, с %s", e.ProbeName, HumanDuration(now.Sub(in.StartedAt)), stamp(in.StartedAt, loc)))
		case in.EndedAt == nil:
			open = append(open, fmt.Sprintf("%s не отвечает %s, с %s.%s", e.ProbeName, HumanDuration(now.Sub(in.StartedAt)), stamp(in.StartedAt, loc), reason(in.Cause)))
		default:
			what := "простой"
			if slow {
				what = "медленные ответы"
			}
			closed = append(closed, fmt.Sprintf("%s: %s %s, %s", e.ProbeName, what,
				HumanDuration(in.EndedAt.Sub(in.StartedAt)), span(in.StartedAt, *in.EndedAt, loc)))
		}
	}
	lines := append(open, closed...)
	if n := len(lines) - maxDigestLines; n > 0 {
		lines = append(lines[:maxDigestLines], fmt.Sprintf("и ещё %d", n))
	}
	return notify.Message{Kind: notify.KindDigest, Title: "Сводка за тихие часы", Text: strings.Join(lines, "\n")}
}
