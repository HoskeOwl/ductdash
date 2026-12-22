package state

import (
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
)

type memPersister struct{ updates []Update }

func (m *memPersister) Save(u Update) { m.updates = append(m.updates, u) }

func newTestTracker(probes []config.Probe, saved []Snapshot) (*Tracker, *memPersister) {
	tr := NewTracker(slog.New(slog.NewTextHandler(io.Discard, nil)))
	p := &memPersister{}
	tr.SetPersister(p)
	tr.Init(probes, saved, t0)
	return tr, p
}

func TestTrackerInit(t *testing.T) {
	probes := []config.Probe{
		{ID: 1, Name: "новая", FailThreshold: 3, OKThreshold: 1},
		{ID: 2, Name: "была DOWN", FailThreshold: 3, OKThreshold: 1},
		{ID: 3, Name: "на паузе в настройках", FailThreshold: 3, OKThreshold: 1, Paused: true},
		{ID: 4, Name: "снята с паузы", FailThreshold: 3, OKThreshold: 1},
	}
	since := t0.Add(-time.Hour)
	saved := []Snapshot{
		{ProbeID: 2, Status: Down, Since: since, FailStreak: 5},
		{ProbeID: 3, Status: Up, Since: since},
		{ProbeID: 4, Status: Paused, Since: since},
		{ProbeID: 99, Status: Down, Since: since}, // the probe is no longer in the settings
	}
	tr, p := newTestTracker(probes, saved)
	tests := []struct {
		id    int64
		want  Status
		since time.Time
	}{
		{1, Unknown, t0},
		{2, Down, since}, // restored from the database
		{3, Paused, t0},
		{4, Unknown, t0},
	}
	for _, tt := range tests {
		v, ok := tr.Get(tt.id)
		if !ok || v.Status != tt.want || !v.Since.Equal(tt.since) {
			t.Errorf("проба %d: %+v, ожидалось %s с %v", tt.id, v, tt.want, tt.since)
		}
	}
	if _, ok := tr.Get(99); ok {
		t.Error("удалённая проба осталась")
	}
	if got := tr.Attention(); got != 1 {
		t.Errorf("Attention = %d", got)
	}
	// New probes and pause changes are saved, a restored DOWN is not rewritten.
	var ids []int64
	for _, u := range p.updates {
		ids = append(ids, u.State.ProbeID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []int64{1, 3, 4}) {
		t.Errorf("сохранены %v", ids)
	}
}

func TestTrackerRecordNotifies(t *testing.T) {
	tr, p := newTestTracker([]config.Probe{{ID: 1, Name: "a", FailThreshold: 2, OKThreshold: 1}}, nil)
	sub := tr.Subscribe()
	defer tr.Unsubscribe(sub)
	p.updates = nil

	seq := results("off")
	if tr.Record(seq[0]) == nil {
		t.Fatal("UNKNOWN→UP без перехода")
	}
	ids, changed := sub.Take()
	if !slices.Equal(ids, []int64{1}) || !changed {
		t.Errorf("после перехода: %v %v", ids, changed)
	}
	tr.Record(seq[1]) // a failure below the threshold: the row changes (latency "—"), the status does not
	ids, changed = sub.Take()
	if !slices.Equal(ids, []int64{1}) || changed {
		t.Errorf("без перехода: %v %v", ids, changed)
	}
	if tr.Record(seq[2]) == nil {
		t.Fatal("нет перехода в DOWN")
	}
	if tr.Attention() != 1 {
		t.Error("счётчик не вырос")
	}
	if len(p.updates) != 3 || p.updates[2].Transition == nil || p.updates[1].Transition != nil || p.updates[0].Result == nil {
		t.Errorf("сохранения: %+v", p.updates)
	}
	if tr.Record(probe.Result{ProbeID: 42, OK: true}) != nil {
		t.Error("результат неизвестной пробы принят")
	}
}

// TestTrackerSync checks that the state of an untouched probe is kept, a new target resets it, and pages get a reload.
func TestTrackerSync(t *testing.T) {
	a := config.Probe{ID: 1, Name: "a", Target: "x", FailThreshold: 1, OKThreshold: 1}
	b := config.Probe{ID: 2, Name: "b", Target: "x", FailThreshold: 1, OKThreshold: 1}
	tr, p := newTestTracker([]config.Probe{a, b}, []Snapshot{{ProbeID: 1, Status: Up, Since: t0}, {ProbeID: 2, Status: Down, Since: t0}})
	sub := tr.Subscribe()
	defer tr.Unsubscribe(sub)
	p.updates = nil
	a.Name, b.Target = "новое имя", "y"
	tr.Sync([]config.Probe{a, b}, t0.Add(time.Minute))
	if v, _ := tr.Get(1); v.Status != Up || v.Name != "новое имя" {
		t.Errorf("нетронутая проба: %+v", v)
	}
	if v, _ := tr.Get(2); v.Status != Unknown {
		t.Errorf("проба с новой целью: %+v", v)
	}
	if len(p.updates) != 1 || p.updates[0].Transition == nil {
		t.Errorf("сохранения: %+v", p.updates)
	}
	if !sub.TakeReload() || sub.TakeReload() {
		t.Error("reload должен прийти один раз")
	}
}
