// Package state runs the probe state machine: current status, success and failure streaks,
// last latency. The monitoring page and SSE take their data from here.
package state

import (
	"time"

	"github.com/HoskeOwl/ductdash/internal/probe"
)

// Status is the state of a probe.
type Status string

// States from the "Probe states" table in spec.md.
const (
	Unknown  Status = "UNKNOWN"
	Up       Status = "UP"
	Degraded Status = "DEGRADED"
	Down     Status = "DOWN"
	Paused   Status = "PAUSED"
)

// Valid reports that the string is a known state.
func (s Status) Valid() bool {
	switch s {
	case Unknown, Up, Degraded, Down, Paused:
		return true
	}
	return false
}

// NeedsAttention selects the probes counted by the menu badge.
func (s Status) NeedsAttention() bool { return s == Down || s == Degraded }

// Thresholds holds the probe thresholds.
type Thresholds struct {
	Fail int // consecutive failures before DOWN; consecutive slow responses before DEGRADED
	OK   int // consecutive successes before UP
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

// Snapshot is the state of a single probe. It is stored in probe_state.
type Snapshot struct {
	ProbeID    int64
	Status     Status
	Since      time.Time // when the probe entered the current state
	FailStreak int       // consecutive failures
	OKStreak   int       // consecutive successes; in DEGRADED, consecutive fast responses
	SlowStreak int       // consecutive slow successful responses
	// LastLatency is the latency of the last check; nil if there was none or it failed.
	LastLatency *time.Duration
	CertUntil   *time.Time
}

// Transition is a probe state change.
type Transition struct {
	ProbeID  int64
	From, To Status
	At       time.Time
	Result   probe.Result
}

// Step applies a check result to the state. It returns the new state and a transition
// if the state has changed. The function is pure: the time is taken from the result.
//
//	UNKNOWN → UP                  the first successful check
//	UNKNOWN, UP, DEGRADED → DOWN  Fail consecutive failures
//	UP → DEGRADED                 Fail consecutive slow responses
//	DEGRADED → UP                 OK consecutive fast responses
//	DOWN → UP or DEGRADED         OK consecutive successes; DEGRADED if the last response is slow
//
// Results for a paused probe do not change the state.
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

	// Streaks.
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
			s.OKStreak = 0 // in DEGRADED we count only fast responses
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

// Pause moves a probe to PAUSED from any state.
func Pause(s Snapshot, at time.Time) (Snapshot, *Transition) {
	if s.Status == Paused {
		return s, nil
	}
	tr := &Transition{ProbeID: s.ProbeID, From: s.Status, To: Paused, At: at}
	s.Status, s.Since = Paused, at
	s.FailStreak, s.OKStreak, s.SlowStreak = 0, 0, 0
	return s, tr
}

// Resume lifts the pause: the probe starts from UNKNOWN.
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
