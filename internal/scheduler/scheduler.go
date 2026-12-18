// Package scheduler запускает пробы по расписанию: одна горутина на активную пробу,
// первый запуск сдвинут на случайную долю интервала, общий семафор ограничивает
// число одновременных проверок.
package scheduler

import (
	"context"
	"log/slog"
	"math/rand/v2"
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
	return &Scheduler{o: o, sem: make(chan struct{}, o.Concurrency)}
}

// Running сообщает, что планировщик запущен. Нужен для /healthz.
func (s *Scheduler) Running() bool { return s.running.Load() }

// Run запускает активные пробы из снапшота и ждёт отмены ctx.
// Возвращается, когда все горутины проб завершились.
func (s *Scheduler) Run(ctx context.Context, snap *config.Snapshot) {
	var wg sync.WaitGroup
	var closers []probe.Closer
	for _, p := range snap.Probes {
		if p.Paused {
			continue
		}
		pr, err := s.o.NewProber(p)
		if err != nil {
			// Настройки уже проверены при сохранении, сюда попадают только сбои окружения.
			s.o.Log.Error("проба не запущена", "probe", p.Name, "id", p.ID, "err", err)
			continue
		}
		if c, ok := pr.(probe.Closer); ok {
			closers = append(closers, c)
		}
		interval := snap.ProbeInterval(p)
		timeout := time.Duration(p.TimeoutMS) * time.Millisecond
		wg.Go(func() { s.loop(ctx, p.ID, pr, interval, timeout) })
	}
	s.running.Store(true)
	s.o.Log.Info("планировщик запущен", "probes", len(snap.Probes))
	<-ctx.Done()
	wg.Wait()
	s.running.Store(false)
	for _, c := range closers {
		_ = c.Close()
	}
}

// loop — горутина одной пробы.
func (s *Scheduler) loop(ctx context.Context, id int64, pr probe.Prober, interval, timeout time.Duration) {
	delay := s.o.Jitter(interval)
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
