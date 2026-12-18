package state

import (
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
)

// Update — то, что нужно сохранить после проверки или смены состояния.
type Update struct {
	State  Snapshot
	Result *probe.Result // nil, если состояние сменилось без проверки (пауза)
	// Transition не nil, если состояние сменилось: такие изменения пишутся сразу.
	Transition *Transition
}

// Persister сохраняет состояние и результаты. Реализация пишет пачками.
type Persister interface {
	Save(u Update)
}

// Tracker хранит состояние всех проб в памяти и рассылает изменения подписчикам.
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
}

// NewTracker создаёт пустой трекер.
func NewTracker(log *slog.Logger) *Tracker {
	return &Tracker{log: log, probes: map[int64]*entry{}, subs: map[*Sub]struct{}{}}
}

// SetPersister задаёт, куда сохранять изменения. Вызывается до запуска проб.
func (t *Tracker) SetPersister(p Persister) {
	t.mu.Lock()
	t.persist = p
	t.mu.Unlock()
}

// Init задаёт список проб из настроек и восстанавливает их состояние из базы.
// Проба на паузе в настройках становится PAUSED, снятая с паузы — UNKNOWN.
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

// Sync применяет изменённые настройки к работающему трекеру. Состояние проб сохраняется,
// а у пробы с новой целью или типом сбрасывается в UNKNOWN. Подписчики получают reload.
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
		// Переход закрывает открытый инцидент без сообщения.
		reset = append(reset, Update{State: s, Transition: &Transition{ProbeID: p.ID, From: e.snap.Status, To: Unknown, At: now}})
		return s, true
	})
	persist := t.persist
	for s := range t.subs {
		s.reloadPage()
	}
	t.mu.Unlock()
	// Сначала сброс, потом пауза: если поменяли и то, и другое, последним запишется PAUSED.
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

// replace собирает новый список проб. prev возвращает прежнее состояние. Вызывается под mu.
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
	}
	t.probes = next
	return updates
}

// Record применяет результат проверки. Возвращает переход, если состояние сменилось.
func (t *Tracker) Record(r probe.Result) *Transition {
	t.mu.Lock()
	e, ok := t.probes[r.ProbeID]
	if !ok {
		t.mu.Unlock()
		return nil
	}
	before := e.snap
	var tr *Transition
	e.snap, tr = Step(e.snap, e.th, r)
	snap, name, persist := e.snap, e.name, t.persist
	changed := tr != nil || !sameLatency(before.LastLatency, snap.LastLatency)
	t.mu.Unlock()

	if persist != nil {
		res := r
		persist.Save(Update{State: snap, Result: &res, Transition: tr})
	}
	if tr != nil {
		t.log.Info("смена состояния пробы", "probe", name, "id", r.ProbeID, "from", tr.From, "to", tr.To, "code", r.Code, "err", r.Err)
	}
	if changed {
		t.notify(r.ProbeID, tr != nil)
	}
	return tr
}

func sameLatency(a, b *time.Duration) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// ProbeView — состояние пробы для страницы.
type ProbeView struct {
	Snapshot
	Name string
}

// Get возвращает состояние одной пробы.
func (t *Tracker) Get(id int64) (ProbeView, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	e, ok := t.probes[id]
	if !ok {
		return ProbeView{}, false
	}
	return ProbeView{Snapshot: e.snap, Name: e.name}, true
}

// All возвращает состояния всех проб в порядке id.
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

// Attention считает пробы в DOWN и DEGRADED для счётчика в меню.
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
