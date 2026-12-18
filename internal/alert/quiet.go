package alert

import (
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
)

// Режимы тихих часов.
const (
	modeSilent = "silent"
	modeDefer  = "defer"
)

// quietUntil сообщает, идут ли у группы тихие часы, и когда они закончатся. Время считается
// в поясе loc, интервал может переходить через полночь. Одинаковые границы — тихих часов нет.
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
		day++ // закончатся завтра
	case m >= to:
		return time.Time{}, false
	}
	until = time.Date(l.Year(), l.Month(), day, to/60, to%60, 0, 0, loc)
	// При переводе часов назад одно и то же местное время бывает дважды.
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
