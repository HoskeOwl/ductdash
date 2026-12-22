package alert

import (
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/HoskeOwl/ductdash/internal/config"
)

func TestQuietUntil(t *testing.T) {
	msk, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatal(err)
	}
	bel, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	at := func(loc *time.Location, s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04:05", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	tests := []struct {
		name     string
		from, to string
		now      time.Time
		loc      *time.Location
		want     string // empty means no quiet hours
	}{
		{"до начала", "23:00", "08:00", at(msk, "2026-12-17 22:59:59"), msk, ""},
		{"ровно начало", "23:00", "08:00", at(msk, "2026-12-17 23:00:00"), msk, "2026-12-18 08:00:00"},
		{"перед полночью", "23:00", "08:00", at(msk, "2026-12-17 23:59:59"), msk, "2026-12-18 08:00:00"},
		{"полночь", "23:00", "08:00", at(msk, "2026-12-18 00:00:00"), msk, "2026-12-18 08:00:00"},
		{"после полуночи", "23:00", "08:00", at(msk, "2026-12-18 07:59:59"), msk, "2026-12-18 08:00:00"},
		{"ровно конец", "23:00", "08:00", at(msk, "2026-12-18 08:00:00"), msk, ""},
		{"через Новый год", "23:00", "08:00", at(msk, "2026-12-31 23:30:00"), msk, "2027-01-01 08:00:00"},
		{"внутри дня", "13:00", "15:30", at(msk, "2026-12-17 14:00:00"), msk, "2026-12-17 15:30:00"},
		{"внутри дня, позже", "13:00", "15:30", at(msk, "2026-12-17 15:30:00"), msk, ""},
		{"до полуночи", "22:00", "00:00", at(msk, "2026-12-17 23:00:00"), msk, "2026-12-18 00:00:00"},
		{"время в UTC, пояс из настроек", "23:00", "08:00", at(time.UTC, "2026-12-17 20:30:00"), msk, "2026-12-18 08:00:00"},
		{"то же время в другом поясе", "23:00", "08:00", at(time.UTC, "2026-12-17 20:30:00"), bel, ""},
		{"ночь перевода вперёд", "23:00", "08:00", at(bel, "2026-03-28 23:30:00"), bel, "2026-03-29 08:00:00"},
		{"ночь перевода назад", "23:00", "08:00", at(bel, "2026-10-24 23:30:00"), bel, "2026-10-25 08:00:00"},
		{"границы совпадают", "08:00", "08:00", at(msk, "2026-12-17 08:00:00"), msk, ""},
		{"не заданы", "", "", at(msk, "2026-12-17 03:00:00"), msk, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			until, ok := quietUntil(config.Group{QuietFrom: tt.from, QuietTo: tt.to}, tt.now, tt.loc)
			if ok != (tt.want != "") {
				t.Fatalf("ok = %v, until = %v", ok, until)
			}
			if ok && !until.Equal(at(tt.loc, tt.want)) {
				t.Errorf("until = %v, нужно %s", until, tt.want)
			}
		})
	}
	// The hour repeated when clocks go back: the end is always ahead.
	now := time.Date(2026, 10, 25, 1, 10, 0, 0, time.UTC) // the second 02:10 in Belgrade
	if until, ok := quietUntil(config.Group{QuietFrom: "23:00", QuietTo: "02:30"}, now, bel); !ok || !until.After(now) {
		t.Errorf("повторный час: %v %v", until, ok)
	}
}
