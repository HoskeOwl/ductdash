package alert

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// day is 12:00 UTC, outside the quiet hours 23:00–08:00.
var day = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

type rig struct {
	t    *testing.T
	path string
	st   *store.Store
	clk  *clock.Fake
	snap *config.Snapshot
	e    *Engine
	tr   *state.Tracker
}

func group(name string, mods ...func(*config.Group)) config.Group {
	g := config.Group{Name: name, Channels: []string{"tg"}, Events: []string{"down", "up", "degraded"}}
	for _, mod := range mods {
		mod(&g)
	}
	return g
}

func quiet(mode string) func(*config.Group) {
	return func(g *config.Group) { g.QuietFrom, g.QuietTo, g.QuietMode = "23:00", "08:00", mode }
}

// newRig creates a database with the probe nas (thresholds 3/1) and the channels tg and mail.
func newRig(t *testing.T, now time.Time, groups ...config.Group) *rig {
	t.Helper()
	r := &rig{t: t, path: filepath.Join(t.TempDir(), store.FileName), clk: clock.NewFake(now)}
	r.open()
	if _, err := r.st.ApplySettings(context.Background(), func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Settings.Timezone = "UTC"
		cur.Channels = []config.Channel{{Name: "tg", URL: "env:TG"}, {Name: "mail", URL: "env:MAIL"}}
		cur.Groups = groups
		p := config.Probe{Name: "nas", Type: config.ProbeHTTP, Target: "http://nas.lan", TimeoutMS: 5000,
			FailThreshold: 3, OKThreshold: 1, HTTP: &config.HTTPSpec{}}
		for _, g := range groups {
			p.Notify = append(p.Notify, g.Name)
		}
		cur.Probes = []config.Probe{p}
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	r.restart()
	return r
}

func (r *rig) open() {
	st, err := store.Open(context.Background(), r.path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.st = st
	r.t.Cleanup(func() { _ = st.Close() })
}

// restart closes the database and assembles everything again, as when the process restarts.
func (r *rig) restart() {
	r.t.Helper()
	_ = r.st.Close()
	r.open()
	ctx := context.Background()
	snap, err := r.st.LoadSnapshot(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	saved, err := r.st.LoadProbeStates(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	r.snap = snap
	r.e = New(Options{Store: r.st, Config: func() *config.Snapshot { return r.snap }, Clock: r.clk, Log: log})
	r.tr = state.NewTracker(log)
	r.tr.Init(snap.Probes, saved, r.clk.Now())
}

type collect struct{ u []state.Update }

func (c *collect) Save(u state.Update) { c.u = append(c.u, u) }

// feed runs checks once a minute: o is fast, s is slow, f is a failure.
// Changes are written by a real ResultWriter.
func (r *rig) feed(seq string) {
	r.t.Helper()
	for _, c := range seq {
		r.clk.Advance(time.Minute)
		res := probe.Result{ProbeID: r.snap.Probes[0].ID, At: r.clk.Now(), Latency: 40 * time.Millisecond, Code: "200"}
		switch c {
		case 'o':
			res.OK = true
		case 's':
			res.OK, res.Degraded, res.Latency = true, true, 1900*time.Millisecond
		default:
			res.Code, res.Err = "", "timeout"
		}
		r.write(func() { r.tr.Record(res) })
	}
}

// write runs fn and writes all tracker changes to the database.
func (r *rig) write(fn func()) {
	c := &collect{}
	r.tr.SetPersister(c)
	fn()
	w := r.st.NewResultWriter(r.clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.SetAlerter(r.e)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	for _, u := range c.u {
		w.Save(u)
	}
	cancel()
	<-done
}

func (r *rig) tick(d time.Duration) {
	r.t.Helper()
	r.clk.Advance(d)
	if err := r.e.Tick(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// drain "delivers" the whole queue and returns messages of the form "channel|kind|title".
func (r *rig) drain() (short []string, msgs []notify.Message) {
	r.t.Helper()
	for {
		items, err := r.st.Heads(context.Background())
		if err != nil {
			r.t.Fatal(err)
		}
		if len(items) == 0 {
			return short, msgs
		}
		for _, it := range items {
			short = append(short, it.ChannelName+"|"+it.Message.Kind+"|"+it.Message.Title)
			msgs = append(msgs, it.Message)
			if err := r.st.Delivered(context.Background(), it, r.clk.Now()); err != nil {
				r.t.Fatal(err)
			}
		}
	}
}

func (r *rig) want(step string, want ...string) []notify.Message {
	r.t.Helper()
	got, msgs := r.drain()
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: сообщения %q, нужно %q", step, got, want)
	}
	return msgs
}

const (
	down   = "tg|down|nas is down"
	up     = "tg|up|nas is up again"
	slow   = "tg|degraded|nas is responding slowly"
	digest = "tg|digest|Quiet hours digest"
	fast   = "tg|up|nas is responding normally again"
)

// TestMessages covers the "Probe states" table: which messages come for a series of checks.
func TestMessages(t *testing.T) {
	only := func(ev ...string) func(*config.Group) { return func(g *config.Group) { g.Events = ev } }
	tests := []struct {
		name string
		seq  string
		g    []config.Group
		want []string
	}{
		{"первый успех", "o", []config.Group{group("a")}, nil},
		{"две неудачи — ещё не падение", "offo", []config.Group{group("a")}, nil},
		{"падение и восстановление", "offfffffo", []config.Group{group("a")}, []string{down, up}},
		{"падение сразу из UNKNOWN", "fffo", []config.Group{group("a")}, []string{down, up}},
		{"два падения", "offfofffo", []config.Group{group("a")}, []string{down, up, down, up}},
		{"медленно и снова быстро", "ossssso", []config.Group{group("a")}, []string{slow, fast}},
		{"медленно без подписки — и «поднялся» нет", "ossso", []config.Group{group("a", only("down", "up"))}, nil},
		{"медленно, упал, поднялся", "osssfffo", []config.Group{group("a")}, []string{slow, down, up}},
		{"знал только о «медленно» — узнает и о восстановлении", "osssfffo", []config.Group{group("a", only("degraded", "up"))}, []string{slow, up}},
		{"поднялся медленным", "offfso", []config.Group{group("a")}, []string{down, up + ", but responding slowly"}},
		{"только «поднялся» без «упал»", "offfo", []config.Group{group("a", only("up"))}, nil},
		{"без подписки на «поднялся»", "offfo", []config.Group{group("a", only("down"))}, []string{down}},
		{"один канал в двух группах — одно сообщение", "offfo", []config.Group{group("a"), group("b")}, []string{down, up}},
		{"«поднялся» из второй группы", "offfo", []config.Group{group("a", only("down")), group("b")}, []string{down, up}},
		{"разные каналы", "offfo", []config.Group{group("a"), group("b", func(g *config.Group) { g.Channels = []string{"mail"} })},
			[]string{down, "mail|down|nas is down", up, "mail|up|nas is up again"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, day, tt.g...)
			var got []string
			for _, c := range tt.seq {
				r.feed(string(c))
				s, _ := r.drain()
				got = append(got, s...)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("получено %q, нужно %q", got, tt.want)
			}
		})
	}
}

func TestMessageText(t *testing.T) {
	r := newRig(t, day, group("a"))
	r.feed("offf")
	m := r.want("упал", down)
	if m[0].Text != "Since 17 Dec 12:04. Cause: timeout." {
		t.Errorf("текст %q", m[0].Text)
	}
	r.feed(strings.Repeat("f", 11) + "o")
	m = r.want("поднялся", up)
	if m[0].Text != "Downtime 12 min: 17 Dec 12:04 to 12:16." {
		t.Errorf("текст %q", m[0].Text)
	}
}

// TestRestart checks that a restart at any point neither adds nor loses messages.
func TestRestart(t *testing.T) {
	const seq = "offffoffffo"
	for cut := range len(seq) + 1 {
		r := newRig(t, day, group("a"))
		r.feed(seq[:cut])
		r.restart() // messages from the outbox have not been sent yet
		r.feed(seq[cut:])
		r.want("рестарт после "+seq[:cut], down, up, down, up)
	}
	// A restart after every check.
	r := newRig(t, day, group("a"))
	for _, c := range seq {
		r.feed(string(c))
		r.restart()
	}
	r.want("рестарт каждый раз", down, up, down, up)
}

func TestPauseClosesSilently(t *testing.T) {
	r := newRig(t, day, group("a"))
	r.feed("offf")
	r.want("упал", down)
	if _, err := r.st.ApplySettings(context.Background(), func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Probes[0].Paused = true
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.write(func() {
		r.tr.Init(r.snap.Probes, []state.Snapshot{{ProbeID: r.snap.Probes[0].ID, Status: state.Down, Since: day}}, r.clk.Now())
	})
	r.want("пауза")
	d, _, err := r.st.OpenAlerts(context.Background())
	if err != nil || len(d) != 0 {
		t.Errorf("инцидент открыт: %v %v", d, err)
	}
}

func TestQuietHours(t *testing.T) {
	evening := time.Date(2026, 12, 17, 22, 0, 0, 0, time.UTC)
	night := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)

	t.Run("silent: сразу, звук решается при отправке", func(t *testing.T) {
		r := newRig(t, night, group("a", quiet("silent")))
		r.feed("offf")
		r.want("ночью", down)
		id := r.snap.Groups[0].ID
		if !r.e.Silent(id, night) || r.e.Silent(id, day) || r.e.Silent(999, night) {
			t.Error("Silent не совпадает с тихими часами")
		}
	})

	t.Run("defer: закрытый инцидент одной строкой", func(t *testing.T) {
		r := newRig(t, night, group("a", quiet("defer")))
		r.feed("offffffo") // 02:04 — 02:08
		r.want("ночью")
		r.restart()
		r.tick(5*time.Hour + 51*time.Minute) // 07:59
		r.want("до конца тихих часов")
		r.tick(time.Minute)
		m := r.want("08:00", digest)
		if m[0].Text != "nas: downtime 4 min, 18 Dec 02:04 to 02:08" {
			t.Errorf("сводка %q", m[0].Text)
		}
		r.tick(time.Hour)
		r.want("сводка одна")
	})

	t.Run("defer: проба ещё лежит, потом поднялась", func(t *testing.T) {
		r := newRig(t, night, group("a", quiet("defer")))
		r.feed("offf")
		r.tick(6 * time.Hour)
		m := r.want("утром", digest)
		if m[0].Text != "nas has been down for 6 h, since 18 Dec 02:04. Cause: timeout." {
			t.Errorf("сводка %q", m[0].Text)
		}
		r.feed("o")
		r.want("днём", up)
	})

	t.Run("defer: сводка раньше нового события", func(t *testing.T) {
		r := newRig(t, night, group("a", quiet("defer")))
		r.feed("offf")
		r.clk.Advance(6 * time.Hour) // Tick has not fired yet
		r.feed("o")
		r.want("порядок", digest, up)
	})

	t.Run("defer: упала вечером, поднялась ночью", func(t *testing.T) {
		r := newRig(t, evening, group("a", quiet("defer")))
		r.feed("offf")
		r.want("вечером", down)
		r.clk.Advance(2 * time.Hour)
		r.feed("o")
		r.want("ночью")
		r.tick(9 * time.Hour)
		r.want("утром", digest)
	})

	t.Run("общий канал: громкая группа важнее отложенной", func(t *testing.T) {
		r := newRig(t, night, group("a", quiet("defer")), group("b"))
		r.feed("offfo")
		r.want("ночью", down, up)
		r.tick(7 * time.Hour)
		r.want("утром")
	})
}

func TestReminders(t *testing.T) {
	hourly := func(g *config.Group) { g.RemindEvery = 3600 }
	reminder := func(d string) string { return "tg|reminder|nas is still down, " + d }

	t.Run("раз в интервал, пока лежит", func(t *testing.T) {
		r := newRig(t, day, group("a", hourly), group("b", hourly)) // shared channel: a single reminder
		r.feed("offf")
		r.want("упал", down)
		r.tick(59 * time.Minute)
		r.want("рано")
		r.tick(time.Minute)
		r.want("через час", reminder("1 h"))
		r.restart()
		r.tick(30 * time.Minute)
		r.want("после рестарта рано")
		r.tick(5 * time.Hour)
		r.want("после простоя одно, а не пачка", reminder("6 h 30 min"))
		r.feed("o")
		r.want("поднялся", up)
		r.tick(3 * time.Hour)
		r.want("после восстановления")
	})

	t.Run("выключены", func(t *testing.T) {
		r := newRig(t, day, group("a"))
		r.feed("offf")
		r.want("упал", down)
		r.tick(10 * time.Hour)
		r.want("без напоминаний")
	})

	t.Run("не копятся, пока канал не работает", func(t *testing.T) {
		r := newRig(t, day, group("a", hourly))
		r.feed("offf")
		for range 5 {
			r.tick(time.Hour)
		}
		r.want("только падение", down)
	})

	t.Run("defer: ночью молчат, сводка сдвигает следующее", func(t *testing.T) {
		r := newRig(t, time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC), group("a", hourly, quiet("defer")))
		r.feed("offf")
		r.tick(3 * time.Hour)
		r.want("ночью")
		r.tick(2*time.Hour + 56*time.Minute)
		r.want("08:00", digest)
		r.tick(59 * time.Minute)
		r.want("рано")
		r.tick(time.Minute)
		r.want("09:00", reminder("6 h 56 min"))
	})
}
