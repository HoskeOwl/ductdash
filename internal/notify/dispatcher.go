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
	// sendTimeout is how long to wait for one whole send.
	sendTimeout = 30 * time.Second
	// dbRetry is the pause after a queue read error.
	dbRetry = 10 * time.Second
	// dbTimeout is how long to wait for the send result to be written.
	dbTimeout = 10 * time.Second
)

// DispatcherOptions holds the sender dependencies.
type DispatcherOptions struct {
	Queue    Queue
	Notifier Notifier
	Clock    clock.Clock
	Log      *slog.Logger
	// Silent reports that the group is in quiet hours now. It is checked at send time:
	// the message may have been waiting for a retry and reached quiet hours later.
	Silent func(groupID int64, now time.Time) bool
	// Changed is called after every attempt: to update the banners on the page.
	Changed func()
}

// Dispatcher processes the outbox. Channels are independent: a failure of one does not delay the others,
// and the order within a channel is preserved.
type Dispatcher struct {
	o    DispatcherOptions
	wake chan struct{}

	mu   sync.Mutex
	busy map[int64]bool // channels that are being sent to right now
	sent map[int64]bool // delivered but not deleted from the database yet: do not send again
}

// NewDispatcher creates a sender. Sending starts after Run.
func NewDispatcher(o DispatcherOptions) *Dispatcher {
	if o.Silent == nil {
		o.Silent = func(int64, time.Time) bool { return false }
	}
	if o.Changed == nil {
		o.Changed = func() {}
	}
	return &Dispatcher{o: o, wake: make(chan struct{}, 1), busy: map[int64]bool{}, sent: map[int64]bool{}}
}

// Wake reports that messages have appeared in the queue.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run sends messages until ctx is canceled. Sends in progress are completed:
// otherwise the message would be sent a second time after a restart.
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

// start launches the sending of ready messages. It returns the pause until the next one;
// idle means there is nothing to wait for except Wake.
func (d *Dispatcher) start(ctx context.Context, wg *sync.WaitGroup) (wait time.Duration, idle bool) {
	if ctx.Err() != nil {
		return 0, true
	}
	// Busy channels are recorded before the queue is read. If a send finishes while the queue is being read,
	// the list still contains the message already sent, and it would go out a second time.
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
			continue // Wake will come when the send finishes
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
		// The database did not record the result: wait instead of spinning in a loop.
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

// attempt makes one attempt and records the result. false means the result was not recorded.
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
