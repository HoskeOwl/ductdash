package alert

import (
	"fmt"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/i18n"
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
		return "code " + r.Code
	}
	return ""
}

func stamp(t time.Time, loc *time.Location) string { return t.In(loc).Format("2 Jan 15:04") }

// span — «17 Dec 14:29 to 14:41», дата второй границы нужна только в другой день.
func span(from, to time.Time, loc *time.Location) string {
	end := stamp(to, loc)
	if from.In(loc).Format("2 Jan") == to.In(loc).Format("2 Jan") {
		end = to.In(loc).Format("15:04")
	}
	return stamp(from, loc) + " to " + end
}

// HumanDuration — «less than a minute», «12 min», «3 h 20 min», «2 d 4 h».
// Уведомления пишутся по-английски и передают l = nil.
func HumanDuration(l *i18n.Locale, d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return l.T("less than a minute")
	case m < 60:
		return l.T("{n} min", "n", m)
	case m < 24*60:
		return join(l, m/60, "{n} h", m%60, "{n} min")
	}
	h := m / 60
	return join(l, h/24, "{n} d", h%24, "{n} h")
}

var _ = []string{i18n.K("{n} h"), i18n.K("{n} d")}

func join(l *i18n.Locale, a int, au string, b int, bu string) string {
	s := l.T(au, "n", a)
	if b == 0 {
		return s
	}
	return s + " " + l.T(bu, "n", b)
}

func reason(c string) string {
	if c == "" {
		return ""
	}
	return " Cause: " + c + "."
}

func downText(name string, in store.Incident, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindDown, Title: name + " is down",
		Text: "Since " + stamp(in.StartedAt, loc) + "." + reason(in.Cause)}
}

func degradedText(name string, in store.Incident, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindDegraded, Title: name + " is responding slowly",
		Text: "Since " + stamp(in.StartedAt, loc) + ". " + in.Cause + "."}
}

// upText — восстановление. slow: проба поднялась, но отвечает медленно.
func upText(name string, in store.Incident, at time.Time, slow bool, loc *time.Location) notify.Message {
	m := notify.Message{Kind: notify.KindUp}
	d := HumanDuration(nil, at.Sub(in.StartedAt))
	if in.Kind == store.IncidentDegraded {
		m.Title = name + " is responding normally again"
		m.Text = "Was slow for " + d + ": " + span(in.StartedAt, at, loc) + "."
		return m
	}
	m.Title = name + " is up again"
	if slow {
		m.Title += ", but responding slowly"
	}
	m.Text = "Downtime " + d + ": " + span(in.StartedAt, at, loc) + "."
	return m
}

func reminderText(name string, in store.Incident, now time.Time, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindReminder, Title: name + " is still down, " + HumanDuration(nil, now.Sub(in.StartedAt)),
		Text: "Since " + stamp(in.StartedAt, loc) + "." + reason(in.Cause)}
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
			open = append(open, fmt.Sprintf("%s has been slow for %s, since %s", e.ProbeName, HumanDuration(nil, now.Sub(in.StartedAt)), stamp(in.StartedAt, loc)))
		case in.EndedAt == nil:
			open = append(open, fmt.Sprintf("%s has been down for %s, since %s.%s", e.ProbeName, HumanDuration(nil, now.Sub(in.StartedAt)), stamp(in.StartedAt, loc), reason(in.Cause)))
		default:
			what := "downtime"
			if slow {
				what = "slow responses"
			}
			closed = append(closed, fmt.Sprintf("%s: %s %s, %s", e.ProbeName, what,
				HumanDuration(nil, in.EndedAt.Sub(in.StartedAt)), span(in.StartedAt, *in.EndedAt, loc)))
		}
	}
	lines := append(open, closed...)
	if n := len(lines) - maxDigestLines; n > 0 {
		lines = append(lines[:maxDigestLines], fmt.Sprintf("and %d more", n))
	}
	return notify.Message{Kind: notify.KindDigest, Title: "Quiet hours digest", Text: strings.Join(lines, "\n")}
}
