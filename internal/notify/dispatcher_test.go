package notify_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/store"
)

var t0 = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func TestBackoff(t *testing.T) {
	want := []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for i, w := range want {
		if got := notify.Backoff(i + 1); got != w {
			t.Errorf("попытка %d: %v, нужно %v", i+1, got, w)
		}
	}
}

// fakeNotifier reports every attempt to the calls channel and responds according to fail.
type fakeNotifier struct {
	mu    sync.Mutex
	fail  map[string]bool // url → whether to fail
	calls chan call
}

type call struct {
	url string
	m   notify.Message
}

func (f *fakeNotifier) Send(_ context.Context, url string, m notify.Message) error {
	f.mu.Lock()
	bad := f.fail[url]
	f.mu.Unlock()
	f.calls <- call{url, m}
	if bad {
		return errors.New("нет сети")
	}
	return nil
}

func (f *fakeNotifier) set(url string, bad bool) {
	f.mu.Lock()
	f.fail[url] = bad
	f.mu.Unlock()
}

type rig struct {
	t     *testing.T
	path  string
	st    *store.Store
	snap  *config.Snapshot
	clk   *clock.Fake
	n     *fakeNotifier
	logs  *syncBuf
	done  chan struct{} // after every recorded attempt
	quiet func(int64, time.Time) bool
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, path: filepath.Join(t.TempDir(), store.FileName), clk: clock.NewFake(t0), logs: &syncBuf{},
		n: &fakeNotifier{fail: map[string]bool{}, calls: make(chan call, 64)}, done: make(chan struct{}, 64)}
	r.open()
	if _, err := r.st.ApplySettings(context.Background(), func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Channels = []config.Channel{{Name: "a", URL: "telegram://SECRET-A@telegram"}, {Name: "b", URL: "telegram://SECRET-B@telegram"}}
		cur.Groups = []config.Group{{Name: "g", Channels: []string{"a", "b"}, Events: []string{"down"}}}
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	var err error
	if r.snap, err = r.st.LoadSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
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

func (r *rig) enqueue(ch int, title string) {
	r.t.Helper()
	if _, err := r.st.UpdateAlerts(context.Background(), func(tx *store.AlertTx) error {
		return tx.Enqueue(context.Background(), store.Target{GroupID: r.snap.Groups[0].ID, ChannelID: r.snap.Channels[ch].ID},
			notify.Message{Kind: notify.KindDown, Title: title}, r.clk.Now())
	}); err != nil {
		r.t.Fatal(err)
	}
}

// start launches the sender and returns a stop function.
func (r *rig) start() (*notify.Dispatcher, func()) {
	d := notify.NewDispatcher(notify.DispatcherOptions{Queue: r.st, Notifier: r.n, Clock: r.clk,
		Log: slog.New(slog.NewTextHandler(r.logs, nil)), Silent: r.quiet, Changed: func() { r.done <- struct{}{} }})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); d.Run(ctx) }()
	return d, func() { cancel(); <-stopped }
}

func (r *rig) next() call {
	r.t.Helper()
	select {
	case c := <-r.n.calls:
		<-r.done
		return c
	case <-time.After(10 * time.Second):
		r.t.Fatal("нет попытки отправки")
		return call{}
	}
}

func (r *rig) noCalls(step string) {
	r.t.Helper()
	select {
	case c := <-r.n.calls:
		r.t.Fatalf("%s: лишняя отправка %v", step, c.m.Title)
	default:
	}
}

const urlA, urlB = "telegram://SECRET-A@telegram", "telegram://SECRET-B@telegram"

// TestRetriesSurviveRestart checks that an undelivered message is retried on schedule, survives a restart
// and is delivered once, the order within a channel is preserved, and another channel does not wait.
func TestRetriesSurviveRestart(t *testing.T) {
	r := newRig(t)
	r.n.set(urlA, true)
	r.enqueue(0, "a1")
	r.enqueue(0, "a2")
	_, stop := r.start()
	if c := r.next(); c.m.Title != "a1" {
		t.Fatalf("первым ушло %s", c.m.Title)
	}
	for i, pause := range []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute} {
		r.clk.BlockUntil(1)
		r.clk.Advance(pause - time.Second)
		r.noCalls("рано")
		r.clk.Advance(time.Second)
		if c := r.next(); c.m.Title != "a1" {
			t.Fatalf("повтор %d: %s", i+1, c.m.Title)
		}
	}
	stop()
	_ = r.st.Close()

	r.open()
	_, failed, err := r.st.OpenAlerts(context.Background())
	if err != nil || len(failed) != 1 || failed[0].Channel != "a" || failed[0].Queued != 2 || !failed[0].Since.Equal(t0) {
		t.Fatalf("сбой канала после рестарта: %+v %v", failed, err)
	}
	r.n.set(urlA, false)
	d, stop := r.start()
	defer stop()
	r.enqueue(1, "b1")
	d.Wake()
	if c := r.next(); c.m.Title != "b1" || c.url != urlB {
		t.Fatalf("второй канал: %+v", c)
	}
	r.clk.BlockUntil(1)
	r.clk.Advance(10 * time.Minute)
	if a, b := r.next(), r.next(); a.m.Title != "a1" || b.m.Title != "a2" {
		t.Fatalf("порядок: %s, %s", a.m.Title, b.m.Title)
	}
	items, err := r.st.Heads(context.Background())
	if err != nil || len(items) != 0 {
		t.Errorf("в очереди осталось %d, %v", len(items), err)
	}
	if _, failed, _ = r.st.OpenAlerts(context.Background()); len(failed) != 0 {
		t.Errorf("сбой не снят: %+v", failed)
	}
	r.noCalls("в конце")
	if s := r.logs.String(); strings.Contains(s, "SECRET") || !strings.Contains(s, "нет сети") {
		t.Errorf("лог: %s", s)
	}
}

func TestExpires(t *testing.T) {
	r := newRig(t)
	r.n.set(urlA, true)
	r.enqueue(0, "a1")
	r.clk.Advance(24*time.Hour - time.Minute)
	_, stop := r.start()
	defer stop()
	r.next() // a failure, the next attempt is still within a day
	r.clk.BlockUntil(1)
	r.clk.Advance(5 * time.Second)
	r.next()
	r.clk.BlockUntil(1)
	r.clk.Advance(30 * time.Second)
	r.next() // the next one is in 2 minutes, which is already past a day
	_, failed, err := r.st.OpenAlerts(context.Background())
	if err != nil || len(failed) != 1 || failed[0].Queued != 0 || failed[0].Dropped != 1 {
		t.Errorf("после суток: %+v %v", failed, err)
	}
}

// TestSilentAtSendTime: a message was queued during the day, and the retry fell into quiet hours.
func TestSilentAtSendTime(t *testing.T) {
	r := newRig(t)
	night := t0.Add(3 * time.Second)
	r.quiet = func(g int64, now time.Time) bool { return g == r.snap.Groups[0].ID && now.After(night) }
	r.n.set(urlA, true)
	r.enqueue(0, "a1")
	_, stop := r.start()
	defer stop()
	if c := r.next(); c.m.Silent {
		t.Error("днём без звука")
	}
	r.clk.BlockUntil(1)
	r.clk.Advance(5 * time.Second)
	if c := r.next(); !c.m.Silent {
		t.Error("ночью со звуком")
	}
}

// staleQueue returns a list read before the send finished only after it has finished.
type staleQueue struct {
	mu     sync.Mutex
	items  []notify.Item
	reads  int
	inSend chan struct{} // the send has started
	resume chan struct{} // the list has been read, the send may finish
	done   chan struct{} // the send result is recorded and the channel is free
}

func (q *staleQueue) Heads(context.Context) ([]notify.Item, error) {
	q.mu.Lock()
	q.reads++
	n, items := q.reads, slices.Clone(q.items)
	q.mu.Unlock()
	if n == 2 {
		close(q.resume)
		<-q.done
	}
	return items, nil
}

func (q *staleQueue) Delivered(context.Context, notify.Item, time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = nil
	return nil
}

func (q *staleQueue) Failed(context.Context, notify.Item, time.Time, time.Time, string) error {
	return nil
}
func (q *staleQueue) Expired(context.Context, notify.Item, time.Time, string) error { return nil }

type countingNotifier struct {
	q     *staleQueue
	calls atomic.Int32
}

func (n *countingNotifier) Send(context.Context, string, notify.Message) error {
	if n.calls.Add(1) == 1 {
		close(n.q.inSend)
		<-n.q.resume
	}
	return nil
}

// The queue was read while the message was still being sent: it must not go out a second time.
func TestStaleQueueDoesNotResend(t *testing.T) {
	q := &staleQueue{items: []notify.Item{{ID: 1, ChannelID: 1}}, inSend: make(chan struct{}), resume: make(chan struct{}), done: make(chan struct{})}
	n := &countingNotifier{q: q}
	var once sync.Once
	d := notify.NewDispatcher(notify.DispatcherOptions{Queue: q, Notifier: n, Clock: clock.NewFake(t0), Log: slog.New(slog.DiscardHandler),
		Changed: func() { once.Do(func() { close(q.done) }) }})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); d.Run(ctx) }()
	<-q.inSend
	d.Wake()
	<-q.done
	// The third read means the stale list has already been processed.
	for {
		q.mu.Lock()
		reads := q.reads
		q.mu.Unlock()
		if reads >= 3 {
			break
		}
		runtime.Gosched()
	}
	cancel()
	<-stopped // Run waits for the sends in progress
	if c := n.calls.Load(); c != 1 {
		t.Errorf("сообщение отправлено %d раз", c)
	}
}
