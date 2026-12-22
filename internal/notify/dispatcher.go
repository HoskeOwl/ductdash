package notify

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
)

const (
	// sendTimeout — сколько ждать одну отправку целиком.
	sendTimeout = 30 * time.Second
	// dbRetry — пауза после ошибки чтения очереди.
	dbRetry = 10 * time.Second
	// dbTimeout — сколько ждать записи результата отправки.
	dbTimeout = 10 * time.Second
)

// DispatcherOptions — зависимости отправителя.
type DispatcherOptions struct {
	Queue    Queue
	Notifier Notifier
	Clock    clock.Clock
	Log      *slog.Logger
	// Silent сообщает, что у группы сейчас тихие часы. Проверяется в момент отправки:
	// сообщение могло ждать повтора и попасть в тихие часы позже.
	Silent func(groupID int64, now time.Time) bool
	// Changed вызывается после каждой попытки: обновить баннеры на странице.
	Changed func()
}

// Dispatcher разбирает outbox. Каналы независимы: сбой одного не задерживает остальные,
// а внутри канала порядок сохраняется.
type Dispatcher struct {
	o    DispatcherOptions
	wake chan struct{}

	mu   sync.Mutex
	busy map[int64]bool // каналы, в которые сейчас идёт отправка
	sent map[int64]bool // доставлены, но ещё не удалены из базы: повторно не отправлять
}

// NewDispatcher создаёт отправителя. Отправка начинается после Run.
func NewDispatcher(o DispatcherOptions) *Dispatcher {
	if o.Silent == nil {
		o.Silent = func(int64, time.Time) bool { return false }
	}
	if o.Changed == nil {
		o.Changed = func() {}
	}
	return &Dispatcher{o: o, wake: make(chan struct{}, 1), busy: map[int64]bool{}, sent: map[int64]bool{}}
}

// Wake сообщает, что в очереди появились сообщения.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run отправляет сообщения до отмены ctx. Начатые отправки доводятся до конца:
// иначе после рестарта сообщение ушло бы второй раз.
func (d *Dispatcher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		wait, idle := d.start(ctx, &wg)
		var timer clock.Timer
		var c <-chan time.Time
		if !idle {
			timer = d.o.Clock.NewTimer(wait)
			c = timer.C()
		}
		select {
		case <-ctx.Done():
		case <-d.wake:
		case <-c:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// start запускает отправку готовых сообщений. Возвращает паузу до следующего;
// idle — ждать нечего, кроме Wake.
func (d *Dispatcher) start(ctx context.Context, wg *sync.WaitGroup) (wait time.Duration, idle bool) {
	if ctx.Err() != nil {
		return 0, true
	}
	// Занятые каналы запоминаются до чтения очереди. Если отправка закончится, пока очередь читается,
	// в списке останется уже отправленное сообщение, и оно ушло бы второй раз.
	d.mu.Lock()
	busy := maps.Clone(d.busy)
	d.mu.Unlock()
	items, err := d.o.Queue.Heads(ctx)
	if err != nil {
		if ctx.Err() == nil {
			d.o.Log.Error("reading the notification queue", "err", err)
		}
		return dbRetry, false
	}
	now := d.o.Clock.Now()
	idle = true
	for _, it := range items {
		if busy[it.ChannelID] {
			continue // по завершении отправки придёт Wake
		}
		if w := it.NextAt.Sub(now); w > 0 {
			if idle || w < wait {
				wait, idle = w, false
			}
			continue
		}
		d.mu.Lock()
		d.busy[it.ChannelID] = true
		d.mu.Unlock()
		wg.Go(func() { d.deliver(ctx, it) })
	}
	return wait, idle
}

func (d *Dispatcher) deliver(ctx context.Context, it Item) {
	ok := d.attempt(context.WithoutCancel(ctx), it)
	if !ok {
		// База не записала результат: не крутимся в цикле, ждём.
		t := d.o.Clock.NewTimer(dbRetry)
		select {
		case <-ctx.Done():
		case <-t.C():
		}
		t.Stop()
	}
	d.mu.Lock()
	delete(d.busy, it.ChannelID)
	d.mu.Unlock()
	d.Wake()
	d.o.Changed()
}

// attempt делает одну попытку и записывает результат. false — результат не записан.
func (d *Dispatcher) attempt(ctx context.Context, it Item) bool {
	d.mu.Lock()
	already := d.sent[it.ID]
	d.mu.Unlock()
	var sendErr error
	if !already {
		m := it.Message
		m.Silent = m.Silent || d.o.Silent(it.GroupID, d.o.Clock.Now())
		sctx, cancel := context.WithTimeout(ctx, sendTimeout)
		sendErr = d.o.Notifier.Send(sctx, it.ChannelURL, m)
		cancel()
	}

	dctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	now := d.o.Clock.Now()
	log := d.o.Log.With("channel", it.ChannelName, "kind", it.Message.Kind, "attempt", it.Attempts+1)
	var err error
	switch {
	case sendErr == nil:
		d.mu.Lock()
		d.sent[it.ID] = true
		d.mu.Unlock()
		if err = d.o.Queue.Delivered(dctx, it, now); err == nil {
			d.mu.Lock()
			delete(d.sent, it.ID)
			d.mu.Unlock()
			log.Info("notification delivered")
		}
	default:
		next := now.Add(Backoff(it.Attempts + 1))
		if next.After(it.CreatedAt.Add(MaxAge)) {
			log.Error("notification not delivered within a day and dropped", "err", sendErr)
			err = d.o.Queue.Expired(dctx, it, now, sendErr.Error())
		} else {
			log.Warn("notification not delivered", "err", sendErr, "next", next)
			err = d.o.Queue.Failed(dctx, it, now, next, sendErr.Error())
		}
	}
	if err != nil {
		log.Error("saving the delivery result", "err", err)
		return false
	}
	return true
}
