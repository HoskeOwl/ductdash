// Package probe performs a single service check: HTTP(S) or gRPC health.
//
// A probe knows nothing about schedules and states: it gets a context with a timeout
// and returns a Result. Client-side errors (no connection, timeout, TLS)
// are always a failure, even if the success codes are set to "*".
package probe

import (
	"context"
	"time"
)

// Result is the outcome of a single check.
type Result struct {
	ProbeID   int64
	At        time.Time
	OK        bool
	Degraded  bool // the response is successful but slower than the threshold
	Latency   time.Duration
	Code      string // "200" for HTTP, "OK" or "UNAVAILABLE" for gRPC
	Err       string // human-readable failure cause, without addresses and headers
	CertUntil *time.Time
}

// Prober performs a check. ctx carries the probe timeout.
type Prober interface {
	Check(ctx context.Context) Result
}

// Closer releases probe resources, such as a gRPC connection.
type Closer interface {
	Close() error
}

// finish fills in the common result fields: latency and degradation.
func finish(r Result, start, end time.Time, degraded time.Duration) Result {
	r.Latency = end.Sub(start)
	if r.Latency < 0 {
		r.Latency = 0
	}
	r.Degraded = r.OK && degraded > 0 && r.Latency > degraded
	return r
}
