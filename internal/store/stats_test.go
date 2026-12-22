package store

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
)

// openWith opens a temporary database with probes and returns their ids.
func openWith(t *testing.T, names ...string) (*Store, []int64) {
	t.Helper()
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		cur.Probes = probeFixture(names...)
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	ids, err := st.probeIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return st, ids
}

type check struct {
	at       time.Time
	ok, slow bool
	ms       int
}

func (s *Store) insert(t *testing.T, id int64, cs ...check) {
	t.Helper()
	tx, err := s.w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if _, err := tx.Exec("INSERT INTO results (probe_id, ts, ok, degraded, latency_ms) VALUES (?, ?, ?, ?, ?)",
			id, c.at.Unix(), c.ok, c.slow, c.ms); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func ms(p *time.Duration) int64 {
	if p == nil {
		return -1
	}
	return p.Milliseconds()
}

// TestRollup compares an hourly rollup with one computed by hand.
func TestRollup(t *testing.T) {
	ctx := context.Background()
	st, ids := openWith(t, "a")
	h := t0.Add(-2 * time.Hour)
	// 20 successes: 10, 20, … 200 ms (shuffled), one of them slow, and two failures of 5000 ms each.
	var cs []check
	for i := range 20 {
		cs = append(cs, check{h.Add(time.Duration(i) * time.Minute), true, i == 3, (i*7%20 + 1) * 10})
	}
	cs = append(cs, check{h.Add(30 * time.Minute), false, false, 5000}, check{h.Add(59*time.Minute + 59*time.Second), false, false, 5000})
	// The next hour has no successes, the current hour is still going.
	cs = append(cs, check{h.Add(time.Hour), false, false, 5000}, check{t0.Add(time.Minute), true, false, 1})
	st.insert(t, ids[0], cs...)

	type row struct{ hour, total, ok, slow, avg, p95, max int64 }
	want := []row{
		{h.Unix(), 22, 20, 1, 105, 190, 200}, // the average is 2100/20; p95 is the 19th of 20
		{h.Add(time.Hour).Unix(), 1, 0, 0, -1, -1, -1},
	}
	read := func() (out []row) {
		t.Helper()
		rows, err := st.r.Query(`SELECT hour, total, ok, degraded, coalesce(lat_avg, -1), coalesce(lat_p95, -1), coalesce(lat_max, -1)
			FROM results_hourly ORDER BY hour`)
		if err != nil {
			t.Fatal(err)
		}
		if err := scanAll(rows, func() error {
			var r row
			err := rows.Scan(&r.hour, &r.total, &r.ok, &r.slow, &r.avg, &r.p95, &r.max)
			out = append(out, r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	now := t0.Add(5 * time.Minute)
	for i := range 2 { // running it again changes nothing
		if err := st.Rollup(ctx, now); err != nil {
			t.Fatal(err)
		}
		if got := read(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("запуск %d: %v, нужно %v", i, got, want)
		}
	}

	// A late result gets into the rollup, and a partially deleted hour does not spoil it.
	st.insert(t, ids[0], check{h.Add(70 * time.Minute), true, false, 40})
	if _, err := st.Purge(ctx, Cutoffs{Results: h.Add(10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := st.Rollup(ctx, now); err != nil {
		t.Fatal(err)
	}
	want[1] = row{h.Add(time.Hour).Unix(), 2, 1, 0, 40, 40, 40}
	if got := read(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("после опоздания: %v, нужно %v", got, want)
	}
}

// TestProbeStats compares uptime and p95 with values computed by hand.
func TestProbeStats(t *testing.T) {
	ctx := context.Background()
	now := t0.Add(30 * time.Minute)
	day := 24 * time.Hour
	series := func(from time.Time, n int, step time.Duration, ok func(i int) bool) (out []check) {
		for i := range n {
			out = append(out, check{from.Add(time.Duration(i) * step), ok(i), false, 50})
		}
		return out
	}
	always := func(int) bool { return true }
	tests := []struct {
		name             string
		checks           []check
		day, week, month Ratio
		avg, p95         int64
	}{
		{name: "нет данных", avg: -1, p95: -1},
		{
			// 1440 checks per day, 3 failures: 99.79%.
			name: "сутки", checks: series(now.Add(-1439*time.Minute), 1440, time.Minute, func(i int) bool { return i < 1437 }),
			day: Ratio{1437, 1440}, week: Ratio{1437, 1440}, month: Ratio{1437, 1440}, avg: 50, p95: 50,
		},
		{
			// DEGRADED is a success. The latency of a failure is not included in the average and p95: (100+200+1900)/3.
			name: "медленные", checks: []check{{now.Add(-3 * time.Minute), true, false, 100}, {now.Add(-2 * time.Minute), true, true, 1900},
				{now.Add(-time.Minute), true, false, 200}, {now, false, false, 5000}},
			day: Ratio{3, 4}, week: Ratio{3, 4}, month: Ratio{3, 4}, avg: 733, p95: 1900,
		},
		{
			// Pause: two days without checks in the middle are not downtime.
			name:   "пауза",
			checks: append(series(now.Add(-4*day), 10, time.Minute, always), series(now.Add(-time.Hour), 10, time.Minute, always)...),
			day:    Ratio{10, 10}, week: Ratio{20, 20}, month: Ratio{20, 20}, avg: 50, p95: 50,
		},
		{
			// 10 checks each 40, 20 and 5 days ago and today; 20 days ago everything failed, 5 days ago half did.
			name: "периоды", checks: append(append(append(series(now.Add(-40*day), 10, time.Minute, always),
				series(now.Add(-20*day), 10, time.Minute, func(int) bool { return false })...),
				series(now.Add(-5*day), 10, time.Minute, func(i int) bool { return i%2 == 0 })...),
				series(now.Add(-10*time.Minute), 10, time.Minute, always)...),
			day: Ratio{10, 10}, week: Ratio{15, 20}, month: Ratio{15, 30}, avg: 50, p95: 50,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st, ids := openWith(t, "a", "b")
			st.insert(t, ids[0], tt.checks...)
			st.insert(t, ids[1], check{now, false, false, 9}) // data of other probes is not mixed in
			// The numbers are the same before and after the rollup: the rest is counted from raw data.
			for _, stage := range []string{"до свёртки", "после свёртки", "без сырых данных"} {
				switch stage {
				case "после свёртки":
					if err := st.Rollup(ctx, now); err != nil {
						t.Fatal(err)
					}
				case "без сырых данных":
					if _, err := st.Purge(ctx, Cutoffs{Results: now.Add(-day)}); err != nil {
						t.Fatal(err)
					}
				}
				all, err := st.ProbeStats(ctx, now)
				if err != nil {
					t.Fatal(err)
				}
				s := all[ids[0]]
				if s.Day != tt.day || s.Week != tt.week || s.Month != tt.month || ms(s.Avg) != tt.avg || ms(s.P95) != tt.p95 {
					t.Errorf("%s: %+v avg %d p95 %d", stage, s, ms(s.Avg), ms(s.P95))
				}
			}
		})
	}
}

func TestIncidentStats(t *testing.T) {
	ctx := context.Background()
	st, ids := openWith(t, "a")
	add := func(kind string, from time.Duration, to any) {
		t.Helper()
		if d, ok := to.(time.Duration); ok {
			to = t0.Add(d).Unix()
		}
		if _, err := st.w.Exec("INSERT INTO incidents (probe_id, kind, started_at, ended_at) VALUES (?, ?, ?, ?)",
			ids[0], kind, t0.Add(from).Unix(), to); err != nil {
			t.Fatal(err)
		}
	}
	day := 24 * time.Hour
	add("down", -40*day, -39*day)                          // before the period
	add("down", -30*day-time.Hour, -30*day+10*time.Minute) // only 10 minutes inside
	add("degraded", -3*day, -2*day)                        // slow responses are not downtime
	add("down", -day, -day+14*time.Minute)
	add("down", -3*time.Minute, nil) // still going
	all, err := st.ProbeStats(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := all[ids[0]].Incidents, (IncidentStats{3, 27 * time.Minute, 14 * time.Minute}); got != want {
		t.Errorf("%+v, нужно %+v", got, want)
	}
	list, err := st.ProbeIncidents(ctx, ids[0], t0.Add(-30*day), 10)
	if err != nil || len(list) != 4 || list[0].EndedAt != nil || list[1].EndedAt == nil {
		t.Errorf("список %+v, %v", list, err)
	}
}

// TestPurgeChunks checks that a cleanup larger than one chunk does not stop writing results and shrinks the file.
func TestPurgeChunks(t *testing.T) {
	ctx := context.Background()
	st, ids := openWith(t, "a")
	old := make([]check, 3*purgeChunk+5)
	for i := range old {
		old[i] = check{t0.AddDate(0, 0, -100).Add(time.Duration(i) * time.Second), true, false, 10}
	}
	st.insert(t, ids[0], old...)
	checkpoint := func() int64 {
		t.Helper()
		if _, err := st.w.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(st.path)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	before := checkpoint()

	m := st.NewMaintainer(func() *config.Snapshot { return &config.Snapshot{} }, clock.NewFake(t0), slog.New(slog.NewTextHandler(io.Discard, nil)))
	done := make(chan error, 1)
	go func() { done <- m.Do(ctx) }()
	const writes = 50
	for i := range writes {
		r := probe.Result{ProbeID: ids[0], At: t0.Add(time.Duration(i) * time.Second), OK: true}
		if err := st.writeBatch(ctx, []probe.Result{r}, nil, nil, nil); err != nil {
			t.Fatalf("запись во время очистки: %v", err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var raw, hourly int64
	if err := st.r.QueryRow("SELECT (SELECT count(*) FROM results), (SELECT sum(total) FROM results_hourly)").Scan(&raw, &hourly); err != nil {
		t.Fatal(err)
	}
	if raw != writes || hourly != int64(len(old)) {
		t.Errorf("сырых %d, в сводках %d", raw, hourly)
	}
	if after := checkpoint(); after >= before/2 {
		t.Errorf("файл не уменьшился: %d → %d", before, after)
	}
}

// TestAutoVacuumUpgrade checks that a database created without auto_vacuum is rebuilt when opened.
func TestAutoVacuumUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), FileName)
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE old (x); INSERT INTO old VALUES (7)"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var mode, x int
	if err := st.r.QueryRow("SELECT (SELECT auto_vacuum FROM pragma_auto_vacuum), (SELECT x FROM old)").Scan(&mode, &x); err != nil || mode != 2 || x != 7 {
		t.Errorf("auto_vacuum = %d, x = %d, %v", mode, x, err)
	}
}

// TestRecentResults checks that after a restart the recent checks are read from the database, oldest first.
func TestRecentResults(t *testing.T) {
	st, ids := openWith(t, "a")
	for i := range 7 {
		st.insert(t, ids[0], check{t0.Add(time.Duration(i) * time.Minute), i != 6, false, i})
	}
	recent, err := st.RecentResults(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	rs := recent[ids[0]]
	if len(rs) != 3 || rs[0].Latency != 4*time.Millisecond || rs[2].OK || !rs[2].At.Equal(t0.Add(6*time.Minute)) {
		t.Errorf("%+v", rs)
	}
	tr := state.NewTracker(slog.New(slog.NewTextHandler(io.Discard, nil)))
	tr.Init([]config.Probe{{ID: ids[0]}}, nil, t0)
	tr.SetRecent(recent)
	for i := range 2 * state.RecentLimit {
		tr.Record(probe.Result{ProbeID: ids[0], At: t0.Add(time.Duration(10+i) * time.Minute), OK: true})
	}
	got := tr.Recent(ids[0])
	if len(got) != state.RecentLimit || !got[len(got)-1].At.Equal(t0.Add(time.Duration(9+2*state.RecentLimit)*time.Minute)) {
		t.Errorf("в памяти %d проверок", len(got))
	}
}
