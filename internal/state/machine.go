// Package state ведёт машину состояний проб: текущий статус, серии успехов и неудач,
// последнее время отклика. Отсюда берут данные страница мониторинга и SSE.
package state

import (
	"time"

	"github.com/HoskeOwl/ductdash/internal/probe"
)

// Status — состояние пробы.
type Status string

// Состояния из таблицы «Состояния пробы» в spec.md.
const (
	Unknown  Status = "UNKNOWN"
	Up       Status = "UP"
	Degraded Status = "DEGRADED"
	Down     Status = "DOWN"
	Paused   Status = "PAUSED"
)

// Valid сообщает, что строка — известное состояние.
func (s Status) Valid() bool {
	switch s {
	case Unknown, Up, Degraded, Down, Paused:
		return true
	}
	return false
}

// NeedsAttention — пробы, которые считает счётчик в меню.
func (s Status) NeedsAttention() bool { return s == Down || s == Degraded }

// Thresholds — пороги пробы.
type Thresholds struct {
	Fail int // неудач подряд до DOWN; медленных ответов подряд до DEGRADED
	OK   int // успехов подряд до UP
}

func (t Thresholds) norm() Thresholds {
	if t.Fail < 1 {
		t.Fail = 1
	}
	if t.OK < 1 {
		t.OK = 1
	}
	return t
}

// Snapshot — состояние одной пробы. Хранится в probe_state.
type Snapshot struct {
	ProbeID    int64
	Status     Status
	Since      time.Time // когда проба перешла в текущее состояние
	FailStreak int       // неудач подряд
	OKStreak   int       // успехов подряд; в DEGRADED — быстрых ответов подряд
	SlowStreak int       // медленных успешных ответов подряд
	// LastLatency — время отклика последней проверки; nil, если её не было или она неудачна.
	LastLatency *time.Duration
	CertUntil   *time.Time
}

// Transition — смена состояния пробы.
type Transition struct {
	ProbeID  int64
	From, To Status
	At       time.Time
	Result   probe.Result
}

// Step применяет результат проверки к состоянию. Возвращает новое состояние и переход,
// если состояние сменилось. Функция чистая: время берётся из результата.
//
//	UNKNOWN → UP                первая успешная проверка
//	UNKNOWN, UP, DEGRADED → DOWN  Fail неудач подряд
//	UP → DEGRADED               Fail медленных ответов подряд
//	DEGRADED → UP               OK быстрых ответов подряд
//	DOWN → UP или DEGRADED      OK успехов подряд; DEGRADED, если последний ответ медленный
//
// Результаты для пробы на паузе не меняют состояние.
func Step(s Snapshot, th Thresholds, r probe.Result) (Snapshot, *Transition) {
	th = th.norm()
	if s.Status == Paused {
		return s, nil
	}
	if !s.Status.Valid() {
		s.Status = Unknown
	}
	if r.OK {
		lat := r.Latency
		s.LastLatency = &lat
	} else {
		s.LastLatency = nil
	}
	if r.CertUntil != nil {
		c := *r.CertUntil
		s.CertUntil = &c
	}

	// Серии.
	if !r.OK {
		s.FailStreak++
		s.OKStreak, s.SlowStreak = 0, 0
	} else {
		s.FailStreak = 0
		if r.Degraded {
			s.SlowStreak++
		} else {
			s.SlowStreak = 0
		}
		if s.Status == Degraded && r.Degraded {
			s.OKStreak = 0 // в DEGRADED считаем только быстрые ответы
		} else {
			s.OKStreak++
		}
	}

	to := s.Status
	switch s.Status {
	case Unknown:
		switch {
		case r.OK:
			to = Up
		case s.FailStreak >= th.Fail:
			to = Down
		}
	case Up:
		switch {
		case s.FailStreak >= th.Fail:
			to = Down
		case s.SlowStreak >= th.Fail:
			to = Degraded
		}
	case Degraded:
		switch {
		case s.FailStreak >= th.Fail:
			to = Down
		case r.OK && !r.Degraded && s.OKStreak >= th.OK:
			to = Up
		}
	case Down:
		if r.OK && s.OKStreak >= th.OK {
			to = Up
			if r.Degraded {
				to = Degraded
			}
		}
	}
	if to == s.Status {
		return s, nil
	}
	tr := &Transition{ProbeID: s.ProbeID, From: s.Status, To: to, At: r.At, Result: r}
	s.Status, s.Since = to, r.At
	if to == Degraded {
		s.OKStreak = 0
	}
	return s, tr
}

// Pause переводит пробу в PAUSED из любого состояния.
func Pause(s Snapshot, at time.Time) (Snapshot, *Transition) {
	if s.Status == Paused {
		return s, nil
	}
	tr := &Transition{ProbeID: s.ProbeID, From: s.Status, To: Paused, At: at}
	s.Status, s.Since = Paused, at
	s.FailStreak, s.OKStreak, s.SlowStreak = 0, 0, 0
	return s, tr
}

// Resume снимает паузу: проба начинает с UNKNOWN.
func Resume(s Snapshot, at time.Time) (Snapshot, *Transition) {
	if s.Status != Paused {
		return s, nil
	}
	tr := &Transition{ProbeID: s.ProbeID, From: Paused, To: Unknown, At: at}
	s.Status, s.Since = Unknown, at
	s.FailStreak, s.OKStreak, s.SlowStreak = 0, 0, 0
	s.LastLatency = nil
	return s, tr
}
