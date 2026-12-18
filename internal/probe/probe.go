// Package probe выполняет одну проверку сервиса: HTTP(S) или gRPC health.
//
// Проба не знает о расписании и состояниях: она получает контекст с таймаутом
// и возвращает Result. Ошибки на стороне клиента (нет соединения, таймаут, TLS)
// всегда считаются неудачей, даже если коды успеха заданы как «*».
package probe

import (
	"context"
	"time"
)

// Result — итог одной проверки.
type Result struct {
	ProbeID   int64
	At        time.Time
	OK        bool
	Degraded  bool // ответ успешный, но медленнее порога
	Latency   time.Duration
	Code      string // "200" для HTTP, "OK" или "UNAVAILABLE" для gRPC
	Err       string // понятная человеку причина неудачи, без адресов и заголовков
	CertUntil *time.Time
}

// Prober выполняет проверку. ctx несёт таймаут пробы.
type Prober interface {
	Check(ctx context.Context) Result
}

// Closer освобождает ресурсы пробы, например соединение gRPC.
type Closer interface {
	Close() error
}

// finish заполняет общие поля результата: время отклика и деградацию.
func finish(r Result, start, end time.Time, degraded time.Duration) Result {
	r.Latency = end.Sub(start)
	if r.Latency < 0 {
		r.Latency = 0
	}
	r.Degraded = r.OK && degraded > 0 && r.Latency > degraded
	return r
}
