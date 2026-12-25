// Package config keeps a snapshot of the settings in memory and validates them.
//
// The snapshot is read from the database as a whole and swapped atomically, so handlers
// always see a consistent set of cards, probes and notifications.
package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Default values from spec.md.
const (
	DefaultIntervalS     = 60
	DefaultTimeoutMS     = 5000
	DefaultFailThreshold = 3
	DefaultOKThreshold   = 1
	DefaultHTTPCodes     = "200-299"
	DefaultGRPCCode      = "OK"
	DefaultMaxRedirects  = 5
	DefaultCertWarnDays  = 14
	DefaultDomainWarn    = 30
	DefaultDomain        = "off" // domain expiry is not checked until it is turned on
	DefaultTheme         = ThemeAuto
	DefaultRawDays       = 90
	DefaultHourlyDays    = 365
	DefaultIncidentsDays = 365
)

// Interface themes.
const (
	ThemeDark  = "dark"
	ThemeLight = "light"
	ThemeAuto  = "auto"
)

// Probe types.
const (
	ProbeHTTP = "http"
	ProbeGRPC = "grpc"
)

// Snapshot is all the service settings at the time of reading. It does not change after publication.
type Snapshot struct {
	Rev      int64
	Settings Settings
	Sections []Section
	Blocks   []Block
	Probes   []Probe // in display order within blocks
	Channels []Channel
	Groups   []Group
}

// Settings holds the general settings from the settings table.
type Settings struct {
	Title            string
	Theme            string // default theme: dark, light, auto; empty means DefaultTheme
	Timezone         string // IANA; empty means the host time zone
	Language         string // site language code: ru; empty means the default language
	DefaultIntervalS int    // 0 — DefaultIntervalS

	// Retention periods in days; 0 means the default value.
	RetentionRawDays       int
	RetentionHourlyDays    int
	RetentionIncidentsDays int

	DomainCheckOff bool // do not check domain registration expiry
	DomainWarnDays int  // how many days ahead to warn about a domain in new probes; 0 means DefaultDomainWarn

	// PasswordHash is the admin password hash (package auth); empty means access without a password.
	// It is not written to YAML.
	PasswordHash string
	// ViewPasswordHash is the hash of the password for viewing; empty means the home page and monitoring are open.
	// It can be set only together with the admin password. It is not written to YAML either.
	ViewPasswordHash string
}

func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// Interval returns the general probe interval in seconds.
func (s Settings) Interval() int { return orDefault(s.DefaultIntervalS, DefaultIntervalS) }

// RawDays returns the retention period of checks in days.
func (s Settings) RawDays() int { return orDefault(s.RetentionRawDays, DefaultRawDays) }

// HourlyDays returns the retention period of hourly rollups in days.
func (s Settings) HourlyDays() int { return orDefault(s.RetentionHourlyDays, DefaultHourlyDays) }

// IncidentsDays returns the retention period of incidents and the notification history in days.
func (s Settings) IncidentsDays() int {
	return orDefault(s.RetentionIncidentsDays, DefaultIncidentsDays)
}

// DomainWarn returns how many days ahead to warn about a domain.
func (s Settings) DomainWarn() int { return orDefault(s.DomainWarnDays, DefaultDomainWarn) }

// Section is a section of the home page.
type Section struct {
	ID    int64
	Name  string
	Icon  string // not shown in the interface, kept for YAML
	Sort  int
	Cards []Card
}

// Card is a link card on the home page.
type Card struct {
	ID          int64
	SectionID   int64
	Name        string
	URL         string
	Description string
	Icon        string // builtin:<name> or card-<id>.<ext>
	Color       string // #rrggbb
	Sort        int
}

// Block is a block of probes on the monitoring page. It does not affect checks or notifications.
type Block struct {
	ID   int64
	Name string
}

// Probe is a monitoring probe. It is not related to cards.
type Probe struct {
	ID            int64
	Name          string
	Type          string
	Target        string
	IntervalS     int // 0 means the general interval from the settings
	TimeoutMS     int
	FailThreshold int
	OKThreshold   int
	Paused        bool
	HTTP          *HTTPSpec // for type=http
	GRPC          *GRPCSpec // for type=grpc
	Notify        []string  // notification group names
	Block         string    // block name; empty means outside blocks
}

// HTTPSpec is the spec field of an HTTP probe.
type HTTPSpec struct {
	Method         string            `json:"method,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	SuccessCodes   string            `json:"success_codes,omitempty"`
	BodyContains   string            `json:"body_contains,omitempty"`
	DegradedMS     int               `json:"degraded_ms,omitempty"`
	MaxRedirects   *int              `json:"max_redirects,omitempty"` // nil — DefaultMaxRedirects
	TLSSkipVerify  bool              `json:"tls_skip_verify,omitempty"`
	CertWarnDays   int               `json:"cert_warn_days,omitempty"`
	Domain         string            `json:"domain,omitempty"` // auto | example.com | off
	DomainWarnDays int               `json:"domain_warn_days,omitempty"`
}

// GRPCSpec is the spec field of a gRPC probe.
type GRPCSpec struct {
	Service      string   `json:"service"`
	TLS          bool     `json:"tls,omitempty"`
	SuccessCodes []string `json:"success_codes,omitempty"`
	DegradedMS   int      `json:"degraded_ms,omitempty"`
}

// Channel is a delivery channel: a shoutrrr URL or env:NAME.
type Channel struct {
	ID   int64
	Name string
	Type string
	URL  string
}

// Group is a notification group.
type Group struct {
	ID          int64
	Name        string
	Channels    []string // channel names
	Events      []string
	QuietFrom   string // HH:MM
	QuietTo     string
	QuietMode   string // silent | defer
	RemindEvery int    // seconds, 0 means no reminders
}

// EffectiveTheme returns the default theme, taking an empty value into account.
func (s Settings) EffectiveTheme() string {
	if s.Theme == "" {
		return DefaultTheme
	}
	return s.Theme
}

// Location returns the display time zone: from the settings, else the host time zone, else UTC.
func (s Settings) Location() *time.Location {
	if s.Timezone != "" {
		if loc, err := time.LoadLocation(s.Timezone); err == nil {
			return loc
		}
	}
	return HostLocation()
}

// HostLocation finds the host time zone from TZ and /etc/localtime, else UTC.
func HostLocation() *time.Location {
	if tz := os.Getenv("TZ"); tz != "" {
		if loc, err := time.LoadLocation(strings.TrimPrefix(tz, ":")); err == nil {
			return loc
		}
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(p, "zoneinfo/"); ok {
			if loc, err := time.LoadLocation(name); err == nil {
				return loc
			}
		}
	}
	return time.UTC
}

// CardCount counts the cards in all sections.
func (s *Snapshot) CardCount() int {
	n := 0
	for _, sec := range s.Sections {
		n += len(sec.Cards)
	}
	return n
}

// BlockProbes is a block and its probes in order. For probes outside blocks, Block is zero.
type BlockProbes struct {
	Block
	Probes []Probe
}

// ProbesByBlock sorts the probes into blocks. It returns all blocks, even empty ones,
// and the last element holds the probes outside blocks.
func (s *Snapshot) ProbesByBlock() []BlockProbes {
	out := make([]BlockProbes, len(s.Blocks)+1)
	idx := make(map[string]int, len(s.Blocks))
	for i, b := range s.Blocks {
		out[i].Block, idx[b.Name] = b, i
	}
	for _, p := range s.Probes {
		i, ok := idx[p.Block]
		if !ok {
			i = len(s.Blocks)
		}
		out[i].Probes = append(out[i].Probes, p)
	}
	return out
}

// Loader reads a snapshot from the storage.
type Loader interface {
	LoadSnapshot(ctx context.Context) (*Snapshot, error)
}

// Applier saves the settings in a single transaction (store.Store).
type Applier interface {
	ApplySettings(ctx context.Context, fn func(cur *Snapshot) (*Snapshot, error)) (*Snapshot, error)
}

// Holder keeps the current snapshot and swaps it atomically.
type Holder struct {
	loader Loader
	cur    atomic.Pointer[Snapshot]

	mu       sync.Mutex // changes go one at a time: subscribers see snapshots in order
	onChange []func(*Snapshot)
}

// OnChange adds a subscriber to new settings. It is called before the first Update.
func (h *Holder) OnChange(fn func(*Snapshot)) { h.onChange = append(h.onChange, fn) }

// Update saves a settings change, publishes the new snapshot and notifies the subscribers.
// fn gets a copy of the settings from the database and may modify it. If fn returns an error or the settings
// fail validation, nothing changes.
func (h *Holder) Update(ctx context.Context, fn func(s *Snapshot) error) (*Snapshot, error) {
	a, ok := h.loader.(Applier)
	if !ok {
		return nil, errors.New("the settings store is read-only")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	next, err := a.ApplySettings(ctx, func(cur *Snapshot) (*Snapshot, error) { return cur, fn(cur) })
	if err != nil {
		return nil, err
	}
	// The write is already committed: a closed tab must not prevent it from being applied.
	if err := h.Reload(context.WithoutCancel(ctx)); err != nil {
		return nil, err
	}
	for _, f := range h.onChange {
		f(h.Get())
	}
	return next, nil
}

// NewHolder reads the first snapshot from the storage.
func NewHolder(ctx context.Context, l Loader) (*Holder, error) {
	h := &Holder{loader: l}
	if err := h.Reload(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

// Get returns the current snapshot. It must not be modified.
func (h *Holder) Get() *Snapshot { return h.cur.Load() }

// Reload rereads the settings and publishes a new snapshot.
func (h *Holder) Reload(ctx context.Context) error {
	s, err := h.loader.LoadSnapshot(ctx)
	if err != nil {
		return fmt.Errorf("reading settings: %w", err)
	}
	h.cur.Store(s)
	return nil
}

// ProbeInterval returns the probe interval, taking the general interval from the settings into account.
func (s *Snapshot) ProbeInterval(p Probe) time.Duration {
	sec := p.IntervalS
	if sec == 0 {
		sec = s.Settings.DefaultIntervalS
	}
	if sec == 0 {
		sec = DefaultIntervalS
	}
	return time.Duration(sec) * time.Second
}
