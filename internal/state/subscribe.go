package state

import "sync"

// Sub is a subscription to probe changes. Changes are coalesced: a slow subscriber
// gets a probe id once, no matter how many checks have passed.
type Sub struct {
	c chan struct{}

	mu        sync.Mutex
	pending   map[int64]struct{}
	attention bool // a status has changed: recompute the badge and the summary
	reload    bool // the settings have changed: redraw the open page
}

// Changes signals that there are changes. They can be collected with Take.
func (s *Sub) Changes() <-chan struct{} { return s.c }

// Take collects the accumulated changes: probe ids and whether a status has changed.
func (s *Sub) Take() (ids []int64, statusChanged bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.pending {
		ids = append(ids, id)
	}
	clear(s.pending)
	statusChanged, s.attention = s.attention, false
	return ids, statusChanged
}

func (s *Sub) push(id int64, statusChanged bool) {
	s.mu.Lock()
	s.pending[id] = struct{}{}
	s.attention = s.attention || statusChanged
	s.mu.Unlock()
	s.signal()
}

func (s *Sub) touch() {
	s.mu.Lock()
	s.attention = true
	s.mu.Unlock()
	s.signal()
}

func (s *Sub) reloadPage() {
	s.mu.Lock()
	s.reload, s.attention = true, true
	s.mu.Unlock()
	s.signal()
}

// TakeReload reports once that the settings have changed.
func (s *Sub) TakeReload() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.reload
	s.reload = false
	return r
}

func (s *Sub) signal() {
	select {
	case s.c <- struct{}{}:
	default:
	}
}

// Subscribe subscribes to changes. The subscription must be closed with Unsubscribe.
func (t *Tracker) Subscribe() *Sub {
	s := &Sub{c: make(chan struct{}, 1), pending: map[int64]struct{}{}}
	t.mu.Lock()
	t.subs[s] = struct{}{}
	t.mu.Unlock()
	return s
}

// Unsubscribe closes a subscription.
func (t *Tracker) Unsubscribe(s *Sub) {
	t.mu.Lock()
	delete(t.subs, s)
	t.mu.Unlock()
}

func (t *Tracker) notify(id int64, statusChanged bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for s := range t.subs {
		s.push(id, statusChanged)
	}
}

// ReloadPages asks open pages to redraw completely.
func (t *Tracker) ReloadPages() {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for s := range t.subs {
		s.reloadPage()
	}
}

// Touch asks subscribers to redraw the shared parts of the page: banners, badge, summary.
// It is needed when notifications change rather than the probes themselves.
func (t *Tracker) Touch() {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for s := range t.subs {
		s.touch()
	}
}
