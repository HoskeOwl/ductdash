package yamlio

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/HoskeOwl/ductdash/internal/config"
)

// was — «was X, will be Y».
func was(x, y string) string {
	show := func(s string) string {
		if s == "" {
			return "empty"
		}
		return s
	}
	return "was " + show(x) + ", will be " + show(y)
}

// details собирает подробности: «Interval: was 60 s, will be 120 s. Success codes: …».
type details []string

func (d *details) add(label, x, y string) {
	if x != y {
		*d = append(*d, label+": "+was(x, y))
	}
}

// note отмечает изменение без значений: они длинные или секретные.
func (d *details) note(changed bool, text string) {
	if changed {
		*d = append(*d, text)
	}
}

func (d details) String() string { return strings.Join(d, ". ") }

func sectionDetail(x, y *config.Section) string {
	switch {
	case x == nil:
		return cards(len(y.Cards))
	case y == nil:
		return "Including its cards: " + strconv.Itoa(len(x.Cards))
	}
	var d details
	d.add("Icon", x.Icon, y.Icon)
	if len(d) == 0 {
		return "The order will change"
	}
	return d.String()
}

func cards(n int) string {
	if n == 0 {
		return "No cards"
	}
	return "Cards: " + strconv.Itoa(n)
}

func cardDetail(x, y config.Card, moved bool) string {
	var d details
	d.add("Link", x.URL, y.URL)
	d.add("Description", x.Description, y.Description)
	d.add("Icon", x.Icon, y.Icon)
	d.add("Color", x.Color, y.Color)
	d.note(moved, "The order will change")
	return d.String()
}

func yes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func seconds(n int) string {
	if n == 0 {
		return "default"
	}
	return strconv.Itoa(n) + " s"
}

func millis(n int) string {
	if n == 0 {
		return "off"
	}
	return strconv.Itoa(n) + " ms"
}

func blockDetail(x, y *config.Block) string {
	switch {
	case x == nil:
		return "On the monitoring page"
	case y == nil:
		return "Only the block, not its probes"
	}
	return "The order will change"
}

func probeDetail(x, y *config.Probe, moved bool) string {
	switch {
	case x == nil:
		return map[string]string{config.ProbeHTTP: "HTTP", config.ProbeGRPC: "gRPC"}[y.Type] + ", " + y.Target
	case y == nil:
		return "Including its check history"
	}
	var d details
	d.add("Type", x.Type, y.Type)
	d.add("Address", x.Target, y.Target)
	d.add("Interval", seconds(x.IntervalS), seconds(y.IntervalS))
	d.add("Timeout", millis(x.TimeoutMS), millis(y.TimeoutMS))
	d.add("Failures before down", strconv.Itoa(x.FailThreshold), strconv.Itoa(y.FailThreshold))
	d.add("Successes before recovery", strconv.Itoa(x.OKThreshold), strconv.Itoa(y.OKThreshold))
	d.add("Paused", yes(x.Paused), yes(y.Paused))
	d.add("Block", x.Block, y.Block)
	d.note(moved, "The order will change")
	d.add("Notification groups", strings.Join(x.Notify, ", "), strings.Join(y.Notify, ", "))
	if a, b := x.HTTP, y.HTTP; a != nil && b != nil {
		d.add("Method", a.Method, b.Method)
		d.add("Success codes", a.SuccessCodes, b.SuccessCodes)
		d.add("Slow threshold", millis(a.DegradedMS), millis(b.DegradedMS))
		d.note(a.BodyContains != b.BodyContains, "Different response text")
		// В заголовках бывают токены, значения не показываем.
		d.note(!equalJSONish(a.Headers, b.Headers), "Different headers")
		d.note(!equalJSONish([]any{a.MaxRedirects, a.TLSSkipVerify, a.CertWarnDays, a.Domain, a.DomainWarnDays},
			[]any{b.MaxRedirects, b.TLSSkipVerify, b.CertWarnDays, b.Domain, b.DomainWarnDays}), "Different advanced settings")
	}
	if a, b := x.GRPC, y.GRPC; a != nil && b != nil {
		d.add("Service", a.Service, b.Service)
		d.add("TLS", yes(a.TLS), yes(b.TLS))
		d.add("Success codes", strings.Join(a.SuccessCodes, ", "), strings.Join(b.SuccessCodes, ", "))
		d.add("Slow threshold", millis(a.DegradedMS), millis(b.DegradedMS))
	}
	return d.String()
}

func channelDetail(x, y *config.Channel) string {
	switch {
	case x == nil:
		return config.DisplayURL(y.URL)
	case y == nil:
		return "Including unsent messages"
	}
	a, b := config.DisplayURL(x.URL), config.DisplayURL(y.URL)
	if x.URL != y.URL && a == b {
		return "Different token or address"
	}
	var d details
	d.add("Address", a, b)
	d.add("Type", x.Type, y.Type)
	return d.String()
}

func quiet(g config.Group) string {
	if g.QuietFrom == "" {
		return "no"
	}
	mode := "silent"
	if g.QuietMode == "defer" {
		mode = "one digest"
	}
	return fmt.Sprintf("%s–%s %s", g.QuietFrom, g.QuietTo, mode)
}

var eventNames = map[string]string{"down": "down", "up": "recovery", "degraded": "slow response",
	"cert": "certificate", "domain": "domain"}

func events(g config.Group) string {
	out := make([]string, len(g.Events))
	for i, e := range g.Events {
		out[i] = eventNames[e]
	}
	return strings.Join(out, ", ")
}

func groupDetail(x, y *config.Group) string {
	switch {
	case x == nil:
		return strings.Join(append(append([]string{}, y.Channels...), events(*y)), ". ")
	case y == nil:
		return "Including its notification history"
	}
	remind := func(g config.Group) string {
		if g.RemindEvery == 0 {
			return "no"
		}
		return "every " + strconv.Itoa(g.RemindEvery/60) + " min"
	}
	var d details
	d.add("Channels", strings.Join(x.Channels, ", "), strings.Join(y.Channels, ", "))
	d.add("Events", events(*x), events(*y))
	d.add("Quiet hours", quiet(*x), quiet(*y))
	d.add("Reminders", remind(*x), remind(*y))
	return d.String()
}
