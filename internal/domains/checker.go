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
	// CheckEvery is how often to query the registry about one domain: registries limit the request rate.
	CheckEvery = 24 * time.Hour
	// pollEvery is how often to look for domains that are due for a check.
	pollEvery = time.Hour
)

// Store is the domains table.
type Store interface {
	Domains(ctx context.Context) ([]store.Domain, error)
	SaveDomain(ctx context.Context, d store.Domain) error
	DeleteDomain(ctx context.Context, name string) error
}

// Lookup finds the registration expiry date (Client).
type Lookup interface {
	Bootstrap(ctx context.Context) (Bootstrap, error)
	Expires(ctx context.Context, b Bootstrap, domain string) (time.Time, string, error)
}

// Options holds the Checker dependencies.
type Options struct {
	Store  Store
	Config func() *config.Snapshot
	Lookup Lookup
	Clock  clock.Clock
	Log    *slog.Logger
}

// Checker updates the expiry dates of the domains used by probes once a day.
type Checker struct {
	o    Options
	wake chan struct{}
}

// NewChecker creates a Checker. Checks start after Run.
func NewChecker(o Options) *Checker {
	return &Checker{o: o, wake: make(chan struct{}, 1)}
}

// Wake asks to look at the changed settings without waiting for the timer.
func (c *Checker) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run checks domains until ctx is canceled.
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

// Check queries the registries about domains not checked for a day and deletes the ones no longer needed.
func (c *Checker) Check(ctx context.Context) error {
	snap := c.o.Config()
	if snap.Settings.DomainCheckOff {
		return nil // the previous dates stay: the check may be turned on again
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
			// The registry was not queried, so checked_at does not change: we will try again in an hour.
			d.LastError = ErrOffline.Error()
		} else {
			until, source, err := c.o.Lookup.Expires(ctx, boot, d.Name)
			if ctx.Err() != nil {
				return ctx.Err() // the service is stopping, this is not a registry response
			}
			now := c.o.Clock.Now().UTC()
			d.CheckedAt, d.LastError = &now, ""
			if err != nil {
				// The previous date stays: a registry failure does not cancel a known expiry date.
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
