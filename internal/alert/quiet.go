package alert

import (
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
)

// Quiet hours modes.
const (
	modeSilent = "silent"
	modeDefer  = "defer"
)

// quietUntil reports whether the group is in quiet hours and when they end. Time is taken
// in the loc time zone, the interval may cross midnight. Equal bounds mean there are no quiet hours.
func quietUntil(g config.Group, now time.Time, loc *time.Location) (until time.Time, ok bool) {
	from, ok1 := minutes(g.QuietFrom)
	to, ok2 := minutes(g.QuietTo)
	if !ok1 || !ok2 || from == to {
		return time.Time{}, false
	}
	l := now.In(loc)
	m := l.Hour()*60 + l.Minute()
	day := l.Day()
	switch {
	case from < to:
		if m < from || m >= to {
			return time.Time{}, false
		}
	case m >= from:
		day++ // they end tomorrow
	case m >= to:
		return time.Time{}, false
	}
	until = time.Date(l.Year(), l.Month(), day, to/60, to%60, 0, 0, loc)
	// When clocks go back, the same local time occurs twice.
	for !until.After(now) {
		until = until.Add(time.Hour)
	}
	return until, true
}

func minutes(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}
