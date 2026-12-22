package admin

import (
	"crypto/rand"
	"sync"
	"time"
)

const (
	stashTTL = 30 * time.Minute
	stashMax = 8
)

// stash keeps in memory what must not be returned to the page: the uploaded YAML and the token from a form
// with an error. Only a random key gets into the HTML.
type stash[T any] struct {
	now func() time.Time

	mu sync.Mutex
	m  map[string]stashItem[T]
}

type stashItem[T any] struct {
	v  T
	at time.Time
}

func (s *stash[T]) put(v T) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	if s.m == nil {
		s.m = map[string]stashItem[T]{}
	}
	for len(s.m) >= stashMax {
		oldest := ""
		for k, x := range s.m {
			if oldest == "" || x.at.Before(s.m[oldest].at) {
				oldest = k
			}
		}
		delete(s.m, oldest)
	}
	id := rand.Text()
	s.m[id] = stashItem[T]{v, s.now()}
	return id
}

func (s *stash[T]) get(id string) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	x, ok := s.m[id]
	return x.v, ok
}

func (s *stash[T]) drop(id string) {
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}

// expire is called with mu held.
func (s *stash[T]) expire() {
	for k, x := range s.m {
		if s.now().Sub(x.at) > stashTTL {
			delete(s.m, k)
		}
	}
}
