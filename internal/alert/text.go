package alert

import (
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// maxDigestLines is how many incidents to list in a digest.
const maxDigestLines = 25

// cause is the failure cause for a message and a banner.
func cause(r probe.Result) string {
	if r.Err != "" {
		return r.Err
	}
	if r.Code != "" {
		return "code " + r.Code
	}
	return ""
}

func stamp(l *i18n.Locale, t time.Time, loc *time.Location) string {
	t = t.In(loc)
	return l.ShortDay(t) + " " + t.Format("15:04")
}

// span formats a period as "17 Dec 14:29 to 14:41", the second date is needed only on a different day.
func span(l *i18n.Locale, from, to time.Time, loc *time.Location) string {
	end := stamp(l, to, loc)
	if from.In(loc).Format("2 Jan") == to.In(loc).Format("2 Jan") {
		end = to.In(loc).Format("15:04")
	}
	return l.T("{from} to {to}", "from", stamp(l, from, loc), "to", end)
}

// HumanDuration — «less than a minute», «12 min», «3 h 20 min», «2 d 4 h».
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

func downText(l *i18n.Locale, name string, in store.Incident, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindDown, Title: l.T("{probe} is down", "probe", name), Text: since(l, in, loc)}
}

// since — «Since 17 Dec 14:29. Cause: timeout.»
func since(l *i18n.Locale, in store.Incident, loc *time.Location) string {
	at := stamp(l, in.StartedAt, loc)
	if in.Cause == "" {
		return l.T("Since {time}.", "time", at)
	}
	return l.T("Since {time}. Cause: {cause}.", "time", at, "cause", CauseText(l, in.Cause))
}

func degradedText(l *i18n.Locale, name string, in store.Incident, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindDegraded, Title: l.T("{probe} is responding slowly", "probe", name),
		Text: l.T("Since {time}. {cause}.", "time", stamp(l, in.StartedAt, loc), "cause", CauseText(l, in.Cause))}
}

// upText is the recovery message. slow: the probe is back up but responds slowly.
func upText(l *i18n.Locale, name string, in store.Incident, at time.Time, slow bool, loc *time.Location) notify.Message {
	m := notify.Message{Kind: notify.KindUp}
	d, sp := HumanDuration(l, at.Sub(in.StartedAt)), span(l, in.StartedAt, at, loc)
	if in.Kind == store.IncidentDegraded {
		m.Title = l.T("{probe} is responding normally again", "probe", name)
		m.Text = l.T("Was slow for {duration}: {span}.", "duration", d, "span", sp)
		return m
	}
	m.Title = l.T("{probe} is up again", "probe", name)
	if slow {
		m.Title = l.T("{probe} is up again, but responding slowly", "probe", name)
	}
	m.Text = l.T("Downtime {duration}: {span}.", "duration", d, "span", sp)
	return m
}

func reminderText(l *i18n.Locale, name string, in store.Incident, now time.Time, loc *time.Location) notify.Message {
	return notify.Message{Kind: notify.KindReminder, Text: since(l, in, loc),
		Title: l.T("{probe} is still down, {duration}", "probe", name, "duration", HumanDuration(l, now.Sub(in.StartedAt)))}
}

// digestText is the quiet hours digest: a line per incident, those still open come first.
func digestText(l *i18n.Locale, events []store.DeferredEvent, now time.Time, loc *time.Location) notify.Message {
	var open, closed []string
	seen := map[int64]bool{}
	for _, e := range events {
		in := e.Incident
		if seen[in.ID] {
			continue
		}
		seen[in.ID] = true
		slow := in.Kind == store.IncidentDegraded
		if in.EndedAt == nil {
			kv := []any{"probe", e.ProbeName, "duration", HumanDuration(l, now.Sub(in.StartedAt)), "time", stamp(l, in.StartedAt, loc)}
			switch {
			case slow:
				open = append(open, l.T("{probe} has been slow for {duration}, since {time}", kv...))
			case in.Cause == "":
				open = append(open, l.T("{probe} has been down for {duration}, since {time}.", kv...))
			default:
				open = append(open, l.T("{probe} has been down for {duration}, since {time}. Cause: {cause}.", append(kv, "cause", CauseText(l, in.Cause))...))
			}
			continue
		}
		kv := []any{"probe", e.ProbeName, "duration", HumanDuration(l, in.EndedAt.Sub(in.StartedAt)), "span", span(l, in.StartedAt, *in.EndedAt, loc)}
		if slow {
			closed = append(closed, l.T("{probe}: slow responses {duration}, {span}", kv...))
		} else {
			closed = append(closed, l.T("{probe}: downtime {duration}, {span}", kv...))
		}
	}
	lines := append(open, closed...)
	if n := len(lines) - maxDigestLines; n > 0 {
		lines = append(lines[:maxDigestLines], l.T("and {n} more", "n", n))
	}
	return notify.Message{Kind: notify.KindDigest, Title: l.T("Quiet hours digest"), Text: strings.Join(lines, "\n")}
}
