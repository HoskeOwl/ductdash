package public

import (
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

func views(statuses ...state.Status) []state.ProbeView {
	out := make([]state.ProbeView, len(statuses))
	for i, s := range statuses {
		out[i] = state.ProbeView{Snapshot: state.Snapshot{ProbeID: int64(i + 1), Status: s}}
	}
	return out
}

func repeat(s state.Status, n int) []state.Status {
	out := make([]state.Status, n)
	for i := range out {
		out[i] = s
	}
	return out
}

func TestSummary(t *testing.T) {
	mockup := append(append(append(repeat(state.Up, 9), state.Down, state.Degraded), state.Paused), state.Unknown)
	tests := []struct {
		in   []state.Status
		want string
	}{
		{mockup, "13 probes: 9 up, 2 need attention, 1 paused, 1 not checked yet"},
		{nil, "No probes yet"},
		{[]state.Status{state.Up}, "1 probe: 1 up"},
		{repeat(state.Up, 2), "2 probes: 2 up"},
		{repeat(state.Unknown, 3), "3 probes: 3 not checked yet"},
		{repeat(state.Up, 21), "21 probes: 21 up"},
		{repeat(state.Down, 11), "11 probes: 11 need attention"},
		{append(repeat(state.Up, 22), state.Down), "23 probes: 22 up, 1 needs attention"},
		{repeat(state.Paused, 5), "5 probes: 5 paused"},
	}
	for _, tt := range tests {
		if got := Summary(views(tt.in...)); got != tt.want {
			t.Errorf("Summary(%d) = %q, ожидалось %q", len(tt.in), got, tt.want)
		}
	}
}

func TestFormatLatency(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "0 ms"},
		{5 * time.Millisecond, "5 ms"},
		{999 * time.Millisecond, "999 ms"},
		{time.Second, "1 s"},
		{1900 * time.Millisecond, "1.9 s"},
		{9940 * time.Millisecond, "9.9 s"},
		{12400 * time.Millisecond, "12 s"},
	}
	for _, tt := range tests {
		if got := FormatLatency(tt.d); got != tt.want {
			t.Errorf("FormatLatency(%v) = %q, ожидалось %q", tt.d, got, tt.want)
		}
	}
}

func TestBuildStatusOrder(t *testing.T) {
	in := []state.ProbeView{
		{Snapshot: state.Snapshot{ProbeID: 1, Status: state.Up}, Name: "бета"},
		{Snapshot: state.Snapshot{ProbeID: 2, Status: state.Paused}, Name: "a"},
		{Snapshot: state.Snapshot{ProbeID: 3, Status: state.Up}, Name: "Альфа"},
		{Snapshot: state.Snapshot{ProbeID: 4, Status: state.Unknown}, Name: "b"},
		{Snapshot: state.Snapshot{ProbeID: 5, Status: state.Degraded}, Name: "c"},
		{Snapshot: state.Snapshot{ProbeID: 6, Status: state.Down}, Name: "z"},
		{Snapshot: state.Snapshot{ProbeID: 7, Status: state.Down}, Name: "Y"},
	}
	want := []int64{7, 6, 5, 4, 2, 3, 1}
	v := BuildStatus(in, func(p state.ProbeView) Row { return NewRow(p, ProbeInfo{}, time.Time{}) })
	for i, r := range v.Rows {
		if r.ID != want[i] {
			t.Fatalf("порядок %v, ожидалось %v", v.Rows, want)
		}
	}
}

func TestPercent(t *testing.T) {
	tests := []struct {
		ok, total int64
		want      string
	}{
		{0, 0, "—"}, {10, 10, "100%"}, {0, 10, "0%"}, {1437, 1440, "99.79%"}, {99999, 100000, "99.99%"}, {1, 20, "5.00%"}, {999, 1000, "99.90%"},
	}
	for _, tt := range tests {
		if got := Percent(store.Ratio{OK: tt.ok, Total: tt.total}); got != tt.want {
			t.Errorf("Percent(%d/%d) = %q, нужно %q", tt.ok, tt.total, got, tt.want)
		}
	}
}

func TestTerms(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		left time.Duration
		want Term
	}{
		{61 * 24 * time.Hour, Term{"61 days", false}}, {14*24*time.Hour + time.Second, Term{"15 days", false}},
		{14 * 24 * time.Hour, Term{"14 days", true}}, {time.Hour, Term{"1 day", true}}, {-time.Hour, Term{"expired", true}},
	}
	for _, tt := range tests {
		if got := newTerm(now.Add(tt.left), now, 14); got != tt.want {
			t.Errorf("%v: %+v, нужно %+v", tt.left, got, tt.want)
		}
	}
}

func TestLasted(t *testing.T) {
	for d, want := range map[time.Duration]string{30 * time.Second: "less than a minute", 17 * time.Minute: "17 minutes", time.Hour: "1 hour",
		125 * time.Minute: "2 hours 5 minutes", 49 * time.Hour: "2 days 1 hour"} {
		if got := lasted(d); got != want {
			t.Errorf("%v: %q, нужно %q", d, got, want)
		}
	}
}
