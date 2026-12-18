// Package scheduler запускает пробы по расписанию: одна горутина на активную пробу,
// первый запуск сдвинут на случайную долю интервала, общий семафор ограничивает
// число одновременных проверок.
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

// DefaultConcurrency — сколько проверок идёт одновременно.
const DefaultConcurrency = 8

// updateSpread — на какое время растягиваются первые проверки после изменения настроек.
const updateSpread = 3 * time.Second

// Recorder принимает результаты проверок.
type Recorder interface {
	Record(r probe.Result) *state.Transition
}

// ProberFactory создаёт пробу по настройкам.
type ProberFactory func(p config.Probe) (probe.Prober, error)

// Options — зависимости планировщика.
type Options struct {
	Clock       clock.Clock
	Log         *slog.Logger
	Recorder    Recorder
	NewProber   ProberFactory
	Concurrency int
	// Jitter возвращает задержку первого запуска в [0, interval). По умолчанию случайная.
	Jitter func(interval time.Duration) time.Duration
}

// Scheduler — планировщик проб.
type Scheduler struct {
	o       Options
	sem     chan struct{}
	running atomic.Bool

	mu      sync.Mutex
	ctx     context.Context // nil до Run
	tasks   map[int64]*task
	pending *config.Snapshot // снапшот, который пришёл до Run
}

// New создаёт планировщик.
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

// Running сообщает, что планировщик запущен. Нужен для /healthz.
func (s *Scheduler) Running() bool { return s.running.Load() }

// task — запущенная проба.
type task struct {
	spec   spec
	cancel context.CancelFunc
	done   chan struct{}
	closer probe.Closer
}

// spec — настройки, от которых зависит проверка. Название, группы и пороги в неё не входят:
// их читают трекер и алерты, перезапускать пробу из-за них не нужно.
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

// Run запускает активные пробы из снапшота и ждёт отмены ctx.
// Возвращается, когда все горутины проб завершились.
func (s *Scheduler) Run(ctx context.Context, snap *config.Snapshot) {
	s.mu.Lock()
	s.ctx = ctx
	// Update мог прийти раньше Run: тогда снапшот при запуске уже устарел.
	if s.pending != nil {
		snap, s.pending = s.pending, nil
	}
	s.start(snap, s.o.Jitter)
	s.running.Store(true)
	s.mu.Unlock()
	s.o.Log.Info("планировщик запущен", "probes", len(snap.Probes))

	<-ctx.Done()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop(func(int64, *task) bool { return true })
	s.running.Store(false)
}

// Update применяет новые настройки: удалённые и изменённые пробы останавливаются, новые
// и изменённые запускаются, остальные продолжают работать по своему расписанию.
// sync вызывается между остановкой и запуском: в этот момент ни одна изменённая проба
// не выполняется, и её состояние можно безопасно сбросить.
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
	// Результат новой настройки ждут сразу, поэтому первый запуск почти без сдвига.
	started := s.start(snap, func(d time.Duration) time.Duration { return s.o.Jitter(min(d, updateSpread)) })
	if stopped+started > 0 {
		s.o.Log.Info("настройки проб применены", "stopped", stopped, "started", started, "kept", len(s.tasks)-started)
	}
}

// start запускает активные пробы, которые ещё не запущены. Вызывается под mu.
func (s *Scheduler) start(snap *config.Snapshot, jitter func(time.Duration) time.Duration) int {
	n := 0
	for _, p := range snap.Probes {
		if p.Paused || s.tasks[p.ID] != nil {
			continue
		}
		pr, err := s.o.NewProber(p)
		if err != nil {
			// Настройки уже проверены при сохранении, сюда попадают только сбои окружения.
			s.o.Log.Error("проба не запущена", "probe", p.Name, "id", p.ID, "err", err)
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

// stop останавливает подходящие пробы и ждёт их завершения. Вызывается под mu.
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

// loop — горутина одной пробы.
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

// check ждёт места в семафоре и выполняет проверку. ok=false — сервис останавливается,
// результат прерванной проверки не записывается.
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
