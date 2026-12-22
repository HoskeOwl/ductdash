package state

import (
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
)

// Update is what has to be saved after a check or a state change.
type Update struct {
	State  Snapshot
	Result *probe.Result // nil if the state changed without a check (pause)
	// Transition is not nil if the state has changed: such changes are written immediately.
	Transition *Transition
}

// Persister saves states and results. The implementation writes in batches.
type Persister interface {
	Save(u Update)
}

// Tracker keeps the state of all probes in memory and sends changes to subscribers.
type Tracker struct {
	log *slog.Logger

	mu      sync.RWMutex
	probes  map[int64]*entry
	persist Persister
	subs    map[*Sub]struct{}
}

type entry struct {
	name        string
	typ, target string
	th          Thresholds
	snap        Snapshot
	recent      []probe.Result // recent checks, oldest first
}

// RecentLimit is how many recent checks of each probe to keep in memory.
const RecentLimit = 50

func (e *entry) remember(r probe.Result) {
	if len(e.recent) >= RecentLimit {
		n := copy(e.recent, e.recent[len(e.recent)-RecentLimit+1:])
		e.recent = e.recent[:n]
	}
	e.recent = append(e.recent, r)
}

// NewTracker creates an empty tracker.
func NewTracker(log *slog.Logger) *Tracker {
	return &Tracker{log: log, probes: map[int64]*entry{}, subs: map[*Sub]struct{}{}}
}

// SetPersister sets where to save changes. It is called before the probes start.
func (t *Tracker) SetPersister(p Persister) {
	t.mu.Lock()
	t.persist = p
	t.mu.Unlock()
}

// Init sets the list of probes from the settings and restores their state from the database.
// A probe paused in the settings becomes PAUSED, one that was unpaused becomes UNKNOWN.
func (t *Tracker) Init(probes []config.Probe, saved []Snapshot, now time.Time) {
	byID := make(map[int64]Snapshot, len(saved))
	for _, s := range saved {
		byID[s.ProbeID] = s
	}
	t.mu.Lock()
	updates := t.replace(probes, now, func(p config.Probe) (Snapshot, bool) {
		s, ok := byID[p.ID]
		return s, ok
	})
	persist := t.persist
	t.mu.Unlock()
	save(persist, updates)
}

// SetRecent sets the recent checks read from the database. It is called after Init, before the probes start.
func (t *Tracker) SetRecent(recent map[int64][]probe.Result) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, e := range t.probes {
		e.recent = recent[id]
	}
}

// Recent returns the recent checks of a probe, oldest first.
func (t *Tracker) Recent(id int64) []probe.Result {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if e, ok := t.probes[id]; ok {
		return slices.Clone(e.recent)
	}
	return nil
}

// Sync applies changed settings to a running tracker. The state of the probes is kept,
// and a probe with a new target or type is reset to UNKNOWN. Subscribers get a reload.
func (t *Tracker) Sync(probes []config.Probe, now time.Time) {
	t.mu.Lock()
	old := t.probes
	var reset []Update
	updates := t.replace(probes, now, func(p config.Probe) (Snapshot, bool) {
		e, ok := old[p.ID]
		if !ok {
			return Snapshot{}, false
		}
		if e.typ == p.Type && e.target == p.Target {
			return e.snap, true
		}
		s := Snapshot{ProbeID: p.ID, Status: Unknown, Since: now}
		// The transition closes an open incident without a message.
		reset = append(reset, Update{State: s, Transition: &Transition{ProbeID: p.ID, From: e.snap.Status, To: Unknown, At: now}})
		return s, true
	})
	persist := t.persist
	for s := range t.subs {
		s.reloadPage()
	}
	t.mu.Unlock()
	// First the reset, then the pause: if both were changed, PAUSED is written last.
	save(persist, append(reset, updates...))
}

func save(p Persister, updates []Update) {
	if p == nil {
		return
	}
	for _, u := range updates {
		p.Save(u)
	}
}

// replace builds a new list of probes. prev returns the previous state. It is called with mu held.
func (t *Tracker) replace(probes []config.Probe, now time.Time, prev func(config.Probe) (Snapshot, bool)) []Update {
	var updates []Update
	next := make(map[int64]*entry, len(probes))
	for _, p := range probes {
		s, ok := prev(p)
		if !ok || !s.Status.Valid() {
			s = Snapshot{ProbeID: p.ID, Status: Unknown, Since: now}
		}
		var tr *Transition
		if p.Paused {
			s, tr = Pause(s, now)
		} else {
			s, tr = Resume(s, now)
		}
		if tr != nil || !ok {
			updates = append(updates, Update{State: s, Transition: tr})
		}
		next[p.ID] = &entry{name: p.Name, typ: p.Type, target: p.Target,
			th: Thresholds{Fail: p.FailThreshold, OK: p.OKThreshold}, snap: s}
		if old := t.probes[p.ID]; old != nil {
			next[p.ID].recent = old.recent
		}
	}
	t.probes = next
	return updates
}

// Record applies a check result. It returns a transition if the state has changed.
func (t *Tracker) Record(r probe.Result) *Transition {
	t.mu.Lock()
	e, ok := t.probes[r.ProbeID]
	if !ok {
		t.mu.Unlock()
		return nil
	}
	e.remember(r)
	var tr *Transition
	e.snap, tr = Step(e.snap, e.th, r)
	snap, name, persist := e.snap, e.name, t.persist
	t.mu.Unlock()

	if persist != nil {
		res := r
		persist.Save(Update{State: snap, Result: &res, Transition: tr})
	}
	if tr != nil {
		t.log.Info("probe status changed", "probe", name, "id", r.ProbeID, "from", tr.From, "to", tr.To, "code", r.Code, "err", r.Err)
	}
	// Even without a status change, the uptime and the list of recent checks change.
	t.notify(r.ProbeID, tr != nil)
	return tr
}

// ProbeView is the probe state for a page.
type ProbeView struct {
	Snapshot
	Name string
}

// Get returns the state of a single probe.
func (t *Tracker) Get(id int64) (ProbeView, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	e, ok := t.probes[id]
	if !ok {
		return ProbeView{}, false
	}
	return ProbeView{Snapshot: e.snap, Name: e.name}, true
}

// All returns the states of all probes ordered by id.
func (t *Tracker) All() []ProbeView {
	t.mu.RLock()
	out := make([]ProbeView, 0, len(t.probes))
	for _, e := range t.probes {
		out = append(out, ProbeView{Snapshot: e.snap, Name: e.name})
	}
	t.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ProbeID < out[j].ProbeID })
	return out
}

// Attention counts the probes in DOWN and DEGRADED for the menu badge.
func (t *Tracker) Attention() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	n := 0
	for _, e := range t.probes {
		if e.snap.Status.NeedsAttention() {
			n++
		}
	}
	return n
}
