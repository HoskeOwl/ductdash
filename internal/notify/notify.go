// Package notify delivers messages: a wrapper around shoutrrr and an outbox queue with retries.
package notify

import (
	"context"
	"time"
)

// Message kinds.
const (
	KindDown     = "down"
	KindUp       = "up"
	KindDegraded = "degraded"
	KindReminder = "reminder"
	KindDigest   = "digest" // digest at the end of quiet hours
	KindCert     = "cert"   // a certificate is about to expire
	KindDomain   = "domain" // a domain registration is about to expire
	KindTest     = "test"   // channel test from the admin panel
)

// Message is a message for a channel. It is stored in the queue as JSON.
type Message struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"` // first line; shown in bold in Telegram, Discord and Slack
	Text   string `json:"text"`
	Silent bool   `json:"silent,omitempty"` // quiet hours: a message without sound; Slack does not support it
}

// Notifier sends a message to a channel by its shoutrrr URL.
// The error text contains neither the channel URL nor its parts: they hold a token.
type Notifier interface {
	Send(ctx context.Context, url string, m Message) error
}

// Item is a message in the outbox queue.
type Item struct {
	ID          int64
	ChannelID   int64
	ChannelName string
	ChannelURL  string // contains a token: do not log
	GroupID     int64  // 0 means the group was deleted
	Message     Message
	CreatedAt   time.Time
	Attempts    int
	NextAt      time.Time
}

// Queue is the message queue in the database. Each channel has its own queue.
type Queue interface {
	// Heads returns the first message of each channel.
	Heads(ctx context.Context) ([]Item, error)
	// Delivered deletes the message and marks the events sent in it.
	Delivered(ctx context.Context, it Item, at time.Time) error
	// Failed records a failure and the time of the next attempt.
	Failed(ctx context.Context, it Item, at, next time.Time, reason string) error
	// Expired deletes a message that could not be delivered within MaxAge.
	Expired(ctx context.Context, it Item, at time.Time, reason string) error
}

// MaxAge is how long sending is retried.
const MaxAge = 24 * time.Hour

var backoff = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}

// Backoff returns the pause after failed attempt number attempt (starting from one):
// 5 s, 30 s, 2 min, then every 10 min.
func Backoff(attempt int) time.Duration {
	return backoff[min(max(attempt, 1), len(backoff))-1]
}
