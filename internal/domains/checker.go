package domains

import (
	"context"
	"log/slog"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/store"
)

const (
	// CheckEvery — как часто спрашивать реестр об одном домене: реестры ограничивают частоту.
	CheckEvery = 24 * time.Hour
	// pollEvery — как часто искать домены, которым пора провериться.
	pollEvery = time.Hour
)

// Store — таблица domains.
type Store interface {
	Domains(ctx context.Context) ([]store.Domain, error)
	SaveDomain(ctx context.Context, d store.Domain) error
	DeleteDomain(ctx context.Context, name string) error
}

// Lookup узнаёт дату окончания регистрации (Client).
type Lookup interface {
	Bootstrap(ctx context.Context) (Bootstrap, error)
	Expires(ctx context.Context, b Bootstrap, domain string) (time.Time, string, error)
}

// Options — зависимости Checker.
type Options struct {
	Store  Store
	Config func() *config.Snapshot
	Lookup Lookup
	Clock  clock.Clock
	Log    *slog.Logger
}

// Checker раз в сутки обновляет сроки доменов, на которые ссылаются пробы.
type Checker struct {
	o    Options
	wake chan struct{}
}

// NewChecker создаёт Checker. Проверки начинаются после Run.
func NewChecker(o Options) *Checker {
	return &Checker{o: o, wake: make(chan struct{}, 1)}
}

// Wake просит посмотреть на изменившиеся настройки, не дожидаясь таймера.
func (c *Checker) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run проверяет домены до отмены ctx.
func (c *Checker) Run(ctx context.Context) {
	for {
		if err := c.Check(ctx); err != nil && ctx.Err() == nil {
			c.o.Log.Error("checking domains", "err", err)
		}
		t := c.o.Clock.NewTimer(pollEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C():
		case <-c.wake:
			t.Stop()
		}
	}
}

// Check спрашивает реестры о доменах, которые не проверялись сутки, и удаляет ненужные.
func (c *Checker) Check(ctx context.Context) error {
	snap := c.o.Config()
	if snap.Settings.DomainCheckOff {
		return nil // прежние даты остаются: проверку могут включить снова
	}
	saved, err := c.o.Store.Domains(ctx)
	if err != nil {
		return err
	}
	known := map[string]store.Domain{}
	for _, d := range saved {
		known[d.Name] = d
	}
	var due []store.Domain
	for _, name := range Wanted(snap) {
		d := known[name]
		delete(known, name)
		d.Name = name
		if d.CheckedAt == nil || c.o.Clock.Now().Sub(*d.CheckedAt) >= CheckEvery {
			due = append(due, d)
		}
	}
	for name := range known {
		if err := c.o.Store.DeleteDomain(ctx, name); err != nil {
			return err
		}
	}
	if len(due) == 0 {
		return nil
	}
	boot, bootErr := c.o.Lookup.Bootstrap(ctx)
	for _, d := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if bootErr != nil {
			// Реестр не спрашивали, поэтому checked_at не меняется: попробуем снова через час.
			d.LastError = ErrOffline.Error()
		} else {
			until, source, err := c.o.Lookup.Expires(ctx, boot, d.Name)
			if ctx.Err() != nil {
				return ctx.Err() // остановка сервиса, а не ответ реестра
			}
			now := c.o.Clock.Now().UTC()
			d.CheckedAt, d.LastError = &now, ""
			if err != nil {
				// Прежняя дата остаётся: сбой реестра не отменяет известный срок.
				d.LastError = err.Error()
				c.o.Log.Warn("domain expiry not retrieved", "domain", d.Name, "err", err)
			} else {
				d.ExpiresAt, d.Source = &until, source
				c.o.Log.Info("domain expiry", "domain", d.Name, "until", until.Format(time.DateOnly), "source", source)
			}
		}
		if err := c.o.Store.SaveDomain(ctx, d); err != nil {
			return err
		}
	}
	if bootErr != nil {
		c.o.Log.Warn("domain expiry dates not updated", "err", bootErr)
	}
	return nil
}
