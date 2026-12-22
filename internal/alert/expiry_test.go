package alert

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/store"
)

func events(ev ...string) func(*config.Group) { return func(g *config.Group) { g.Events = ev } }

func TestCrossed(t *testing.T) {
	const d = 24 * time.Hour
	tests := []struct {
		left  time.Duration
		first int
		want  int
		ok    bool
	}{
		{31 * d, 30, 0, false}, {30*d + time.Second, 30, 0, false}, {30 * d, 30, 30, true}, {15 * d, 30, 30, true},
		{14 * d, 30, 14, true}, {5 * d, 30, 7, true}, {d, 30, 1, true}, {-d, 30, 1, true},
		{10 * d, 10, 10, true}, {7 * d, 10, 7, true}, {14 * d, 10, 0, false}, {3 * d, 5, 5, true}, {60 * d, 60, 60, true},
	}
	for _, tt := range tests {
		got, ok := crossed(day.Add(tt.left), day, tt.first)
		if got != tt.want || ok != tt.ok {
			t.Errorf("осталось %v, первый порог %d: %d %v, нужно %d %v", tt.left, tt.first, got, ok, tt.want, tt.ok)
		}
	}
}

// queued returns the titles of queued messages and clears the queue as if everything was delivered.
func (r *rig) queued() []string {
	r.t.Helper()
	ctx := context.Background()
	if err := r.e.Tick(ctx); err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for {
		heads, err := r.st.Heads(ctx)
		if err != nil {
			r.t.Fatal(err)
		}
		if len(heads) == 0 {
			return out
		}
		for _, it := range heads {
			out = append(out, it.ChannelName+": "+it.Message.Title)
			if err := r.st.Delivered(ctx, it, r.clk.Now()); err != nil {
				r.t.Fatal(err)
			}
		}
	}
}

func (r *rig) expect(step string, want ...string) {
	r.t.Helper()
	if got := r.queued(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		r.t.Errorf("%s: %q, нужно %q", step, got, want)
	}
}

func (r *rig) cert(until time.Time) {
	r.t.Helper()
	r.clk.Advance(time.Minute)
	r.write(func() {
		r.tr.Record(probe.Result{ProbeID: r.snap.Probes[0].ID, At: r.clk.Now(), OK: true, CertUntil: &until})
	})
}

func TestCertWarning(t *testing.T) {
	// The tg channel belongs to two groups: there is one message. A group without the cert event is silent.
	r := newRig(t, day, group("a", events("cert")), group("b", events("cert", "down")), group("c", events("down"), func(g *config.Group) { g.Channels = []string{"mail"} }))
	until := day.AddDate(0, 0, 15)
	r.cert(until)
	r.expect("ещё рано")
	r.clk.Advance(24 * time.Hour)
	r.expect("порог", "tg: Certificate for nas expires in 14 days")
	r.expect("повтора нет")
	r.restart()
	r.clk.Advance(72 * time.Hour)
	r.expect("после рестарта повтора нет")
	r.cert(day.AddDate(1, 0, 0))
	r.expect("продлили")
	r.cert(r.clk.Now().AddDate(0, 0, 3))
	r.expect("новый срок", "tg: Certificate for nas expires in 3 days")
}

func TestCertWarningPaused(t *testing.T) {
	r := newRig(t, day, group("a", events("cert")))
	r.cert(day.AddDate(0, 0, 3))
	r.snap.Probes[0].Paused = true
	r.expect("на паузе")
}

func TestCertWarningQuiet(t *testing.T) {
	night := time.Date(2026, 12, 17, 23, 30, 0, 0, time.UTC)
	r := newRig(t, night, group("a", events("cert"), quiet("defer")))
	r.cert(night.AddDate(0, 0, 5))
	r.expect("тихие часы")
	r.clk.Advance(9 * time.Hour)
	r.expect("утром", "tg: Certificate for nas expires in 5 days")

	r = newRig(t, night, group("a", events("cert"), quiet("silent")))
	r.cert(night.AddDate(0, 0, 5))
	r.expect("без звука уходит сразу", "tg: Certificate for nas expires in 5 days")
}

func TestDomainWarning(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, day, group("a", events("domain")))
	r.snap.Probes[0].HTTP.Domain = "example.com"
	second := r.snap.Probes[0] // a second probe of the same domain and the same group
	second.ID, second.Name = 99, "cloud"
	r.snap.Probes = append(r.snap.Probes, second)
	until := day.AddDate(0, 0, 31)
	save := func(at time.Time) {
		t.Helper()
		now := r.clk.Now()
		if err := r.st.SaveDomain(ctx, store.Domain{Name: "example.com", ExpiresAt: &at, Source: "rdap", CheckedAt: &now}); err != nil {
			t.Fatal(err)
		}
	}
	save(until)
	r.expect("31 день")
	days := 31
	for _, s := range []struct {
		left int
		text string
	}{{30, "30 days"}, {20, ""}, {14, "14 days"}, {8, ""}, {7, "7 days"}, {2, ""}, {1, "1 day"}} {
		r.clk.Advance(time.Duration(days-s.left) * 24 * time.Hour)
		days = s.left
		save(until.Add(time.Hour)) // another source has the same date but a different time
		save(until)
		if s.text == "" {
			r.expect("между порогами")
			continue
		}
		r.expect(s.text, "tg: Domain example.com expires in "+s.text)
		r.expect("повтор " + s.text)
	}
	// After a renewal the cycle starts again, and missed thresholds are not caught up.
	save(r.clk.Now().AddDate(0, 0, 5))
	r.expect("новый срок", "tg: Domain example.com expires in 5 days")
	r.snap.Settings.DomainCheckOff = true
	save(r.clk.Now().AddDate(0, 0, 1))
	r.expect("выключено в настройках")
}
