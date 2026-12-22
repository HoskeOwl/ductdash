package scheduler

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

var t0 = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// chanRecorder passes results to a channel so that the test can wait for a check without sleep.
type chanRecorder struct{ c chan probe.Result }

func (r chanRecorder) Record(res probe.Result) *state.Transition {
	r.c <- res
	return nil
}

type fakeProber struct {
	clk *clock.Fake
	n   atomic.Int32
}

func (p *fakeProber) Check(context.Context) probe.Result {
	p.n.Add(1)
	return probe.Result{At: p.clk.Now(), OK: true}
}

func run(t *testing.T, s *Scheduler, snap *config.Snapshot) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx, snap) }()
	return func() {
		cancel()
		<-done
		if s.Running() {
			t.Error("планировщик остался запущенным")
		}
	}
}

// TestSchedule checks that the first run comes after the jitter, then once per interval; a paused probe does not run.
func TestSchedule(t *testing.T) {
	clk := clock.NewFake(t0)
	rec := chanRecorder{make(chan probe.Result)}
	probers := map[int64]*fakeProber{}
	var mu sync.Mutex
	s := New(Options{
		Clock: clk, Log: discard(), Recorder: rec,
		Jitter: func(d time.Duration) time.Duration { return d / 6 },
		NewProber: func(p config.Probe) (probe.Prober, error) {
			mu.Lock()
			defer mu.Unlock()
			fp := &fakeProber{clk: clk}
			probers[p.ID] = fp
			return fp, nil
		},
	})
	snap := &config.Snapshot{
		Settings: config.Settings{DefaultIntervalS: 120},
		Probes: []config.Probe{
			{ID: 1, Name: "раз в минуту", IntervalS: 60, TimeoutMS: 1000},
			{ID: 2, Name: "на паузе", IntervalS: 60, TimeoutMS: 1000, Paused: true},
			{ID: 3, Name: "общий интервал", TimeoutMS: 1000},
		},
	}
	stop := run(t, s, snap)
	defer stop()
	clk.BlockUntil(2)

	steps := []struct {
		advance time.Duration
		want    []int64 // which probes will be checked
	}{
		{9 * time.Second, nil},         // 9 s: the jitter of probe 1 is 10 s
		{time.Second, []int64{1}},      // 10 s
		{10 * time.Second, []int64{3}}, // 20 s: the jitter of the general interval, 120/6
		{50 * time.Second, []int64{1}}, // 70 s
		{60 * time.Second, []int64{1}}, // 130 s
		{10 * time.Second, []int64{3}}, // 140 s
		{49 * time.Second, nil},        // 189 s
		{time.Second, []int64{1}},      // 190 s
	}
	elapsed := time.Duration(0)
	for i, st := range steps {
		elapsed += st.advance
		clk.Advance(st.advance)
		for _, id := range st.want {
			r := <-rec.c
			if r.ProbeID != id {
				t.Fatalf("шаг %d (%v): проверена проба %d, ожидалась %d", i, elapsed, r.ProbeID, id)
			}
		}
		clk.BlockUntil(2)
		select {
		case r := <-rec.c:
			t.Fatalf("шаг %d (%v): лишняя проверка пробы %d", i, elapsed, r.ProbeID)
		default:
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := probers[2]; ok {
		t.Error("проба на паузе запущена")
	}
}

// blockingProber waits until the test releases it and counts simultaneous checks.
type blockingProber struct {
	active, peak *atomic.Int32
	entered      chan struct{}
	release      chan struct{}
}

func (p blockingProber) Check(ctx context.Context) probe.Result {
	n := p.active.Add(1)
	for {
		m := p.peak.Load()
		if n <= m || p.peak.CompareAndSwap(m, n) {
			break
		}
	}
	p.entered <- struct{}{}
	<-p.release
	p.active.Add(-1)
	return probe.Result{OK: true}
}

// TestConcurrencyLimit checks that the semaphore lets through at most Concurrency checks at once.
func TestConcurrencyLimit(t *testing.T) {
	clk := clock.NewFake(t0)
	var active, peak atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	rec := chanRecorder{make(chan probe.Result, 10)}
	s := New(Options{
		Clock: clk, Log: discard(), Recorder: rec, Concurrency: 2,
		Jitter: func(time.Duration) time.Duration { return time.Second },
		NewProber: func(config.Probe) (probe.Prober, error) {
			return blockingProber{&active, &peak, entered, release}, nil
		},
	})
	var probes []config.Probe
	for i := range 5 {
		probes = append(probes, config.Probe{ID: int64(i + 1), IntervalS: 60, TimeoutMS: 1000})
	}
	stop := run(t, s, &config.Snapshot{Probes: probes})
	clk.BlockUntil(5)
	clk.Advance(time.Second)
	for range 5 {
		<-entered
		release <- struct{}{}
	}
	for range 5 {
		<-rec.c
	}
	stop()
	if p := peak.Load(); p > 2 {
		t.Errorf("одновременно шло %d проверок при лимите 2", p)
	}
}

// TestStoppedServiceGoesDown checks that a stopped service becomes DOWN after three consecutive failures.
func TestStoppedServiceGoesDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	clk := clock.NewFake(t0)
	tracker := state.NewTracker(discard())
	p := config.Probe{ID: 1, Name: "svc", Type: config.ProbeHTTP, Target: srv.URL, IntervalS: 60,
		TimeoutMS: 5000, FailThreshold: 3, OKThreshold: 1, HTTP: &config.HTTPSpec{}}
	tracker.Init([]config.Probe{p}, nil, clk.Now())
	rec := chanRecorder{make(chan probe.Result)}
	tr := probe.NewTransports()
	defer tr.CloseIdle()
	s := New(Options{
		Clock: clk, Log: discard(), Recorder: rec,
		Jitter:    func(time.Duration) time.Duration { return 0 },
		NewProber: NewFactory(tr, clk.Now),
	})
	stop := run(t, s, &config.Snapshot{Probes: []config.Probe{p}})
	defer stop()

	check := func() state.Status {
		tracker.Record(<-rec.c)
		v, _ := tracker.Get(1)
		return v.Status
	}
	if st := check(); st != state.Up {
		t.Fatalf("работающий сервис: %s", st)
	}
	srv.Close()
	tr.CloseIdle()
	for i, want := range []state.Status{state.Up, state.Up, state.Down} {
		clk.BlockUntil(1)
		clk.Advance(time.Minute)
		if st := check(); st != want {
			t.Fatalf("неудача %d: %s, ожидалось %s", i+1, st, want)
		}
	}
	if tracker.Attention() != 1 {
		t.Error("счётчик не вырос")
	}
}

// TestUpdate covers hot reload: an untouched probe is not restarted, a changed and a new one are started, a deleted one is stopped.
func TestUpdate(t *testing.T) {
	clk := clock.NewFake(t0)
	rec := chanRecorder{make(chan probe.Result)}
	var mu sync.Mutex
	created := map[int64]int{}
	s := New(Options{
		Clock: clk, Log: discard(), Recorder: rec,
		Jitter: func(d time.Duration) time.Duration { return d / 6 },
		NewProber: func(p config.Probe) (probe.Prober, error) {
			mu.Lock()
			defer mu.Unlock()
			created[p.ID]++
			return &fakeProber{clk: clk}, nil
		},
	})
	p := func(id int64, name, target string) config.Probe {
		return config.Probe{ID: id, Name: name, Target: target, IntervalS: 60, TimeoutMS: 1000}
	}
	stop := run(t, s, &config.Snapshot{Probes: []config.Probe{p(1, "a", "x"), p(2, "b", "x"), p(3, "c", "x")}})
	defer stop()
	clk.BlockUntil(3)

	synced := false
	s.Update(&config.Snapshot{Probes: []config.Probe{p(1, "a", "x"), p(2, "b", "y"), p(4, "d", "x")}}, func() { synced = true })
	if !synced {
		t.Error("sync не вызван")
	}
	mu.Lock()
	got := [5]int{0, created[1], created[2], created[3], created[4]}
	mu.Unlock()
	if want := [5]int{0, 1, 2, 1, 1}; got != want {
		t.Errorf("запуски проб %v, нужно %v", got, want)
	}
	clk.BlockUntil(3)
	clk.Advance(10 * time.Second)
	seen := map[int64]bool{}
	for range 3 {
		seen[(<-rec.c).ProbeID] = true
	}
	if !seen[1] || !seen[2] || !seen[4] {
		t.Errorf("проверены %v", seen)
	}
}
