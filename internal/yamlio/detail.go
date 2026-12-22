package yamlio

import (
	"fmt"
	"strconv"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
)

// was — «was X, will be Y».
func was(l *i18n.Locale, x, y string) string {
	show := func(s string) string {
		if s == "" {
			return l.T("empty")
		}
		return s
	}
	return l.T("was {old}, will be {new}", "old", show(x), "new", show(y))
}

// details collects the details: "Interval: was 60 s, will be 120 s. Success codes: …".
type details struct {
	l    *i18n.Locale
	list []string
}

func (d *details) add(label, x, y string) {
	if x != y {
		d.list = append(d.list, label+": "+was(d.l, x, y))
	}
}

// note marks a change without the values: they are long or secret.
func (d *details) note(changed bool, text string) {
	if changed {
		d.list = append(d.list, text)
	}
}

func (d *details) String() string { return d.l.Sentences(d.list) }

func sectionDetail(l *i18n.Locale, x, y *config.Section) string {
	switch {
	case x == nil:
		return cards(l, len(y.Cards))
	case y == nil:
		return l.T("Including its cards: {n}", "n", len(x.Cards))
	}
	d := details{l: l}
	d.add(l.T("Icon"), x.Icon, y.Icon)
	if len(d.list) == 0 {
		return l.T("The order will change")
	}
	return d.String()
}

func cards(l *i18n.Locale, n int) string {
	if n == 0 {
		return l.T("No cards")
	}
	return l.T("Cards: {n}", "n", n)
}

func cardDetail(l *i18n.Locale, x, y config.Card, moved bool) string {
	d := details{l: l}
	d.add(l.T("Link"), x.URL, y.URL)
	d.add(l.T("Description"), x.Description, y.Description)
	d.add(l.T("Icon"), x.Icon, y.Icon)
	d.add(l.T("Color"), x.Color, y.Color)
	d.note(moved, l.T("The order will change"))
	return d.String()
}

func yes(l *i18n.Locale, b bool) string {
	if b {
		return l.T("yes")
	}
	return l.T("no")
}

func seconds(l *i18n.Locale, n int) string {
	if n == 0 {
		return l.T("default")
	}
	return l.T("{n} s", "n", n)
}

func millis(l *i18n.Locale, n int) string {
	if n == 0 {
		return l.T("off")
	}
	return l.T("{n} ms", "n", n)
}

func blockDetail(l *i18n.Locale, x, y *config.Block) string {
	switch {
	case x == nil:
		return l.T("On the monitoring page")
	case y == nil:
		return l.T("Only the block, not its probes")
	}
	return l.T("The order will change")
}

func probeDetail(l *i18n.Locale, x, y *config.Probe, moved bool) string {
	switch {
	case x == nil:
		return map[string]string{config.ProbeHTTP: "HTTP", config.ProbeGRPC: "gRPC"}[y.Type] + ", " + y.Target
	case y == nil:
		return l.T("Including its check history")
	}
	d := details{l: l}
	d.add(l.T("Type"), x.Type, y.Type)
	d.add(l.T("Address"), x.Target, y.Target)
	d.add(l.T("Interval"), seconds(l, x.IntervalS), seconds(l, y.IntervalS))
	d.add(l.T("Timeout"), millis(l, x.TimeoutMS), millis(l, y.TimeoutMS))
	d.add(l.T("Failures before down"), strconv.Itoa(x.FailThreshold), strconv.Itoa(y.FailThreshold))
	d.add(l.T("Successes before recovery"), strconv.Itoa(x.OKThreshold), strconv.Itoa(y.OKThreshold))
	d.add(l.T("Paused"), yes(l, x.Paused), yes(l, y.Paused))
	d.add(l.T("Block"), x.Block, y.Block)
	d.note(moved, l.T("The order will change"))
	d.add(l.T("Notification groups"), l.List(x.Notify), l.List(y.Notify))
	if a, b := x.HTTP, y.HTTP; a != nil && b != nil {
		d.add(l.T("Method"), a.Method, b.Method)
		d.add(l.T("Success codes"), a.SuccessCodes, b.SuccessCodes)
		d.add(l.T("Slow threshold"), millis(l, a.DegradedMS), millis(l, b.DegradedMS))
		d.note(a.BodyContains != b.BodyContains, l.T("Different response text"))
		// Headers may contain tokens, we do not show the values.
		d.note(!equalJSONish(a.Headers, b.Headers), l.T("Different headers"))
		d.note(!equalJSONish([]any{a.MaxRedirects, a.TLSSkipVerify, a.CertWarnDays, a.Domain, a.DomainWarnDays},
			[]any{b.MaxRedirects, b.TLSSkipVerify, b.CertWarnDays, b.Domain, b.DomainWarnDays}), l.T("Different advanced settings"))
	}
	if a, b := x.GRPC, y.GRPC; a != nil && b != nil {
		d.add(l.T("Service"), a.Service, b.Service)
		d.add("TLS", yes(l, a.TLS), yes(l, b.TLS))
		d.add(l.T("Success codes"), l.List(a.SuccessCodes), l.List(b.SuccessCodes))
		d.add(l.T("Slow threshold"), millis(l, a.DegradedMS), millis(l, b.DegradedMS))
	}
	return d.String()
}

func channelDetail(l *i18n.Locale, x, y *config.Channel) string {
	switch {
	case x == nil:
		return config.DisplayURL(y.URL)
	case y == nil:
		return l.T("Including unsent messages")
	}
	a, b := config.DisplayURL(x.URL), config.DisplayURL(y.URL)
	if x.URL != y.URL && a == b {
		return l.T("Different token or address")
	}
	d := details{l: l}
	d.add(l.T("Address"), a, b)
	d.add(l.T("Type"), x.Type, y.Type)
	return d.String()
}

func quiet(l *i18n.Locale, g config.Group) string {
	if g.QuietFrom == "" {
		return l.T("no")
	}
	mode := l.T("silent")
	if g.QuietMode == "defer" {
		mode = l.T("one digest")
	}
	return fmt.Sprintf("%s–%s %s", g.QuietFrom, g.QuietTo, mode)
}

var eventNames = map[string]string{"down": i18n.K("event|down"), "up": i18n.K("event|recovery"), "degraded": i18n.K("event|slow response"),
	"cert": i18n.K("event|certificate"), "domain": i18n.K("event|domain")}

func events(l *i18n.Locale, g config.Group) string {
	out := make([]string, len(g.Events))
	for i, e := range g.Events {
		out[i] = l.T(eventNames[e])
	}
	return l.List(out)
}

func groupDetail(l *i18n.Locale, x, y *config.Group) string {
	switch {
	case x == nil:
		return l.Sentences(append(append([]string{}, y.Channels...), events(l, *y)))
	case y == nil:
		return l.T("Including its notification history")
	}
	remind := func(g config.Group) string {
		if g.RemindEvery == 0 {
			return l.T("no")
		}
		return l.T("every {n} min", "n", g.RemindEvery/60)
	}
	d := details{l: l}
	d.add(l.T("Channels"), l.List(x.Channels), l.List(y.Channels))
	d.add(l.T("Events"), events(l, *x), events(l, *y))
	d.add(l.T("Quiet hours"), quiet(l, *x), quiet(l, *y))
	d.add(l.T("Reminders"), remind(*x), remind(*y))
	return d.String()
}
