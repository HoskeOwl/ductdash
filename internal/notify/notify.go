// Package notify доставляет сообщения: обёртка над shoutrrr и очередь outbox с повторами.
package notify

import (
	"context"
	"time"
)

// Виды сообщений.
const (
	KindDown     = "down"
	KindUp       = "up"
	KindDegraded = "degraded"
	KindReminder = "reminder"
	KindDigest   = "digest" // сводка в конце тихих часов
	KindCert     = "cert"   // истекает сертификат
	KindDomain   = "domain" // истекает регистрация домена
	KindTest     = "test"   // проверка канала из админки
)

// Message — сообщение для канала. В очереди хранится как JSON.
type Message struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"` // первая строка; в Telegram выделяется жирным
	Text   string `json:"text"`
	Silent bool   `json:"silent,omitempty"` // тихие часы: сообщение без звука
}

// Notifier отправляет сообщение в канал по URL shoutrrr.
// Текст ошибки не содержит URL канала и его частей: в них токен.
type Notifier interface {
	Send(ctx context.Context, url string, m Message) error
}

// Item — сообщение в очереди outbox.
type Item struct {
	ID          int64
	ChannelID   int64
	ChannelName string
	ChannelURL  string // содержит токен: не логировать
	GroupID     int64  // 0 — группа удалена
	Message     Message
	CreatedAt   time.Time
	Attempts    int
	NextAt      time.Time
}

// Queue — очередь сообщений в базе. У каждого канала своя очередь.
type Queue interface {
	// Heads возвращает первое сообщение каждого канала.
	Heads(ctx context.Context) ([]Item, error)
	// Delivered удаляет сообщение и отмечает события, которые в нём ушли.
	Delivered(ctx context.Context, it Item, at time.Time) error
	// Failed записывает неудачу и время следующей попытки.
	Failed(ctx context.Context, it Item, at, next time.Time, reason string) error
	// Expired удаляет сообщение, которое не удалось доставить за MaxAge.
	Expired(ctx context.Context, it Item, at time.Time, reason string) error
}

// MaxAge — сколько времени повторяется отправка.
const MaxAge = 24 * time.Hour

var backoff = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}

// Backoff возвращает паузу после неудачной попытки с номером attempt (с единицы):
// 5 с, 30 с, 2 мин, далее каждые 10 мин.
func Backoff(attempt int) time.Duration {
	return backoff[min(max(attempt, 1), len(backoff))-1]
}
