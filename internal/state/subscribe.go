package state

import "sync"

// Sub — подписка на изменения проб. Изменения склеиваются: медленный подписчик
// получит id пробы один раз, сколько бы проверок ни прошло.
type Sub struct {
	c chan struct{}

	mu        sync.Mutex
	pending   map[int64]struct{}
	attention bool // менялся статус: пересчитать счётчик и сводку
	reload    bool // менялись настройки: перерисовать открытую страницу
}

// Changes — сигнал, что есть изменения. Забрать их можно через Take.
func (s *Sub) Changes() <-chan struct{} { return s.c }

// Take забирает накопленные изменения: id проб и признак смены статуса.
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

// TakeReload сообщает один раз, что настройки изменились.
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

// Subscribe подписывает на изменения. Подписку нужно закрыть через Unsubscribe.
func (t *Tracker) Subscribe() *Sub {
	s := &Sub{c: make(chan struct{}, 1), pending: map[int64]struct{}{}}
	t.mu.Lock()
	t.subs[s] = struct{}{}
	t.mu.Unlock()
	return s
}

// Unsubscribe закрывает подписку.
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

// ReloadPages просит открытые страницы перерисоваться целиком.
func (t *Tracker) ReloadPages() {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for s := range t.subs {
		s.reloadPage()
	}
}

// Touch просит подписчиков перерисовать общие части страницы: баннеры, счётчик, сводку.
// Нужен, когда меняются уведомления, а не сами пробы.
func (t *Tracker) Touch() {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for s := range t.subs {
		s.touch()
	}
}
