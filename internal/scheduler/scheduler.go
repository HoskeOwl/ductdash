// Package scheduler runs probes on a schedule: one goroutine per active probe,
// the first run is shifted by a random part of the interval, and a shared semaphore limits
// the number of simultaneous checks.
package scheduler

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

// DefaultConcurrency is how many checks run at the same time.
const DefaultConcurrency = 8

// updateSpread is the period over which the first checks are spread after a settings change.
const updateSpread = 3 * time.Second

// Recorder receives check results.
type Recorder interface {
	Record(r probe.Result) *state.Transition
}

// ProberFactory creates a probe from the settings.
type ProberFactory func(p config.Probe) (probe.Prober, error)

// Options holds the scheduler dependencies.
type Options struct {
	Clock       clock.Clock
	Log         *slog.Logger
	Recorder    Recorder
	NewProber   ProberFactory
	Concurrency int
	// Jitter returns the delay of the first run in [0, interval). Random by default.
	Jitter func(interval time.Duration) time.Duration
}

// Scheduler is the probe scheduler.
type Scheduler struct {
	o       Options
	sem     chan struct{}
	running atomic.Bool

	mu      sync.Mutex
	ctx     context.Context // nil before Run
	tasks   map[int64]*task
	pending *config.Snapshot // the snapshot that arrived before Run
}

// New creates a scheduler.
func New(o Options) *Scheduler {
	if o.Clock == nil {
		o.Clock = clock.Real()
	}
	if o.Concurrency < 1 {
		o.Concurrency = DefaultConcurrency
	}
	if o.Jitter == nil {
		o.Jitter = func(d time.Duration) time.Duration {
			if d <= 0 {
				return 0
			}
			return time.Duration(rand.Int64N(int64(d)))
		}
	}
	return &Scheduler{o: o, sem: make(chan struct{}, o.Concurrency), tasks: map[int64]*task{}}
}

// Running reports that the scheduler is running. It is needed for /healthz.
func (s *Scheduler) Running() bool { return s.running.Load() }

// task is a running probe.
type task struct {
	spec   spec
	cancel context.CancelFunc
	done   chan struct{}
	closer probe.Closer
}

// spec holds the settings a check depends on. The name, groups and thresholds are not included:
// the tracker and alerts read them, there is no need to restart the probe because of them.
type spec struct {
	typ, target       string
	interval, timeout time.Duration
	http              *config.HTTPSpec
	grpc              *config.GRPCSpec
}

func specOf(snap *config.Snapshot, p config.Probe) spec {
	return spec{typ: p.Type, target: p.Target, interval: snap.ProbeInterval(p),
		timeout: time.Duration(p.TimeoutMS) * time.Millisecond, http: p.HTTP, grpc: p.GRPC}
}

// Run starts the active probes from the snapshot and waits for ctx to be canceled.
// It returns when all probe goroutines have finished.
func (s *Scheduler) Run(ctx context.Context, snap *config.Snapshot) {
	s.mu.Lock()
	s.ctx = ctx
	// Update may have come before Run: then the snapshot given at startup is already outdated.
	if s.pending != nil {
		snap, s.pending = s.pending, nil
	}
	s.start(snap, s.o.Jitter)
	s.running.Store(true)
	s.mu.Unlock()
	s.o.Log.Info("scheduler started", "probes", len(snap.Probes))

	<-ctx.Done()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop(func(int64, *task) bool { return true })
	s.running.Store(false)
}

// Update applies new settings: deleted and changed probes are stopped, new
// and changed ones are started, the rest keep running on their schedule.
// sync is called between stopping and starting: at that moment none of the changed probes
// is running, and their state can be safely reset.
func (s *Scheduler) Update(snap *config.Snapshot, sync func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		s.pending = snap
		sync()
		return
	}
	want := map[int64]spec{}
	for _, p := range snap.Probes {
		if !p.Paused {
			want[p.ID] = specOf(snap, p)
		}
	}
	stopped := s.stop(func(id int64, t *task) bool {
		w, ok := want[id]
		return !ok || !reflect.DeepEqual(w, t.spec)
	})
	sync()
	if s.ctx.Err() != nil {
		return
	}
	// The result of a new setting is expected right away, so the first run has almost no shift.
	started := s.start(snap, func(d time.Duration) time.Duration { return s.o.Jitter(min(d, updateSpread)) })
	if stopped+started > 0 {
		s.o.Log.Info("probe settings applied", "stopped", stopped, "started", started, "kept", len(s.tasks)-started)
	}
}

// start launches the active probes that are not running yet. It is called with mu held.
func (s *Scheduler) start(snap *config.Snapshot, jitter func(time.Duration) time.Duration) int {
	n := 0
	for _, p := range snap.Probes {
		if p.Paused || s.tasks[p.ID] != nil {
			continue
		}
		pr, err := s.o.NewProber(p)
		if err != nil {
			// The settings were already validated when saved, only environment failures get here.
			s.o.Log.Error("probe not started", "probe", p.Name, "id", p.ID, "err", err)
			continue
		}
		sp := specOf(snap, p)
		ctx, cancel := context.WithCancel(s.ctx)
		t := &task{spec: sp, cancel: cancel, done: make(chan struct{})}
		t.closer, _ = pr.(probe.Closer)
		s.tasks[p.ID] = t
		n++
		go func() {
			defer close(t.done)
			s.loop(ctx, p.ID, pr, jitter(sp.interval), sp.interval, sp.timeout)
		}()
	}
	return n
}

// stop stops the matching probes and waits for them to finish. It is called with mu held.
func (s *Scheduler) stop(match func(id int64, t *task) bool) int {
	var out []*task
	for id, t := range s.tasks {
		if match(id, t) {
			t.cancel()
			out = append(out, t)
			delete(s.tasks, id)
		}
	}
	for _, t := range out {
		<-t.done
		if t.closer != nil {
			_ = t.closer.Close()
		}
	}
	return len(out)
}

// loop is the goroutine of a single probe.
func (s *Scheduler) loop(ctx context.Context, id int64, pr probe.Prober, delay, interval, timeout time.Duration) {
	for {
		t := s.o.Clock.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C():
		}
		started := s.o.Clock.Now()
		res, ok := s.check(ctx, pr, timeout)
		if !ok {
			return
		}
		res.ProbeID = id
		s.o.Recorder.Record(res)
		delay = max(interval-s.o.Clock.Now().Sub(started), 0)
	}
}

// check waits for a slot in the semaphore and performs the check. ok=false means the service is stopping,
// the result of an interrupted check is not recorded.
func (s *Scheduler) check(ctx context.Context, pr probe.Prober, timeout time.Duration) (probe.Result, bool) {
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return probe.Result{}, false
	}
	defer func() { <-s.sem }()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := pr.Check(cctx)
	if ctx.Err() != nil {
		return probe.Result{}, false
	}
	return res, true
}
