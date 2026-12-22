// Package yamlio converts settings to YAML and back: import, export and diff.
package yamlio

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
)

// Version is the file format version.
const Version = 1

// Document is an export file: home page, probes and notifications.
type Document struct {
	Version       int           `yaml:"version"`
	Dashboard     Dashboard     `yaml:"dashboard"`
	ProbeBlocks   []string      `yaml:"probe_blocks,omitempty,flow"` // order of blocks on the monitoring page
	Probes        []Probe       `yaml:"probes,omitempty"`
	Notifications Notifications `yaml:"notifications,omitempty"`
}

// Dashboard is the home page part of the file.
type Dashboard struct {
	Title    string    `yaml:"title,omitempty"`
	Timezone string    `yaml:"timezone,omitempty"`
	Sections []Section `yaml:"sections,omitempty"`
}

// Section is a section with cards.
type Section struct {
	Name  string `yaml:"name"`
	Icon  string `yaml:"icon,omitempty"`
	Cards []Card `yaml:"cards,omitempty"`
}

// Card is a link card.
type Card struct {
	Name        string `yaml:"name"`
	URL         string `yaml:"url"`
	Description string `yaml:"description,omitempty"`
	Icon        string `yaml:"icon,omitempty"`
	Color       string `yaml:"color,omitempty"`
}

// Probe is a probe. HTTP and gRPC fields are on the same level, as in spec.md.
type Probe struct {
	Name          string   `yaml:"name"`
	Type          string   `yaml:"type"`
	Target        string   `yaml:"target"`
	Interval      Duration `yaml:"interval,omitempty"`
	Timeout       Duration `yaml:"timeout,omitempty"`
	FailThreshold int      `yaml:"fail_threshold,omitempty"`
	OKThreshold   int      `yaml:"ok_threshold,omitempty"`
	Paused        bool     `yaml:"paused,omitempty"`

	Method         string            `yaml:"method,omitempty"`
	Headers        map[string]string `yaml:"headers,omitempty"`
	SuccessCodes   Codes             `yaml:"success_codes,omitempty"`
	BodyContains   string            `yaml:"body_contains,omitempty"`
	DegradedAfter  Duration          `yaml:"degraded_after,omitempty"`
	MaxRedirects   *int              `yaml:"max_redirects,omitempty"`
	TLSSkipVerify  bool              `yaml:"tls_skip_verify,omitempty"`
	CertWarnDays   int               `yaml:"cert_warn_days,omitempty"`
	Domain         string            `yaml:"domain,omitempty"`
	DomainWarnDays int               `yaml:"domain_warn_days,omitempty"`

	Service string `yaml:"service,omitempty"`
	TLS     bool   `yaml:"tls,omitempty"`

	Block  string   `yaml:"block,omitempty"`
	Notify []string `yaml:"notify,omitempty,flow"`
}

// Notifications holds channels and groups.
type Notifications struct {
	Channels []Channel `yaml:"channels,omitempty"`
	Groups   []Group   `yaml:"groups,omitempty"`
}

// Channel is a delivery channel.
type Channel struct {
	Name string `yaml:"name"`
	Type string `yaml:"type,omitempty"`
	URL  string `yaml:"url"`
}

// Group is a notification group.
type Group struct {
	Name        string      `yaml:"name"`
	Channels    []string    `yaml:"channels,flow"`
	Events      []string    `yaml:"events,flow"`
	QuietHours  *QuietHours `yaml:"quiet_hours,omitempty"`
	RemindEvery Duration    `yaml:"remind_every,omitempty"`
}

// QuietHours are the quiet hours of a group.
type QuietHours struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
	Mode string `yaml:"mode"`
}

// Duration is a duration in YAML: 60s, 1500ms, 1h. A number without a unit means seconds.
type Duration time.Duration

// UnmarshalYAML parses a duration string or a number of seconds.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: expected a duration", n.Line)
	}
	if sec, err := strconv.Atoi(n.Value); err == nil {
		*d = Duration(time.Duration(sec) * time.Second)
		return nil
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: duration %q: expected a value like 60s, 1500ms, or 1h", n.Line, n.Value)
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML writes a duration in the largest whole units: 1h, 90s, 1500ms.
func (d Duration) MarshalYAML() (any, error) { return FormatDuration(time.Duration(d)), nil }

// IsZero is needed for omitempty.
func (d Duration) IsZero() bool { return d == 0 }

// FormatDuration writes a duration in the form understood by time.ParseDuration.
func FormatDuration(d time.Duration) string {
	switch {
	case d == 0:
		return "0s"
	case d%time.Hour == 0:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	case d%time.Second == 0:
		return strconv.FormatInt(int64(d/time.Second), 10) + "s"
	default:
		return strconv.FormatInt(int64(d/time.Millisecond), 10) + "ms"
	}
}

// Codes are success codes: a string of ranges for HTTP (200-209,301) or a list for gRPC ([OK]).
type Codes struct {
	Values []string
	List   bool // written as a list in the file
}

// UnmarshalYAML accepts both a string and a list.
func (c *Codes) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		*c = Codes{Values: []string{n.Value}}
	case yaml.SequenceNode:
		c.List = true
		c.Values = nil
		for _, item := range n.Content {
			if item.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: a success code must be a string", item.Line)
			}
			c.Values = append(c.Values, item.Value)
		}
	default:
		return fmt.Errorf("line %d: success codes must be a string or a list", n.Line)
	}
	return nil
}

// MarshalYAML writes a list on one line, and a string as is.
func (c Codes) MarshalYAML() (any, error) {
	if !c.List {
		return strings.Join(c.Values, ","), nil
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, v := range c.Values {
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: v})
	}
	return n, nil
}

// IsZero is needed for omitempty.
func (c Codes) IsZero() bool { return len(c.Values) == 0 }

// Decode reads a document. Unknown fields are an error: a typo must not be silently lost.
func Decode(r io.Reader) (*Document, error) {
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	var doc Document
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, i18n.M("the file is empty")
		}
		return nil, fmt.Errorf("parsing YAML: %w", err)
	}
	if doc.Version != Version {
		return nil, i18n.M("file version {got}, supported version is {want}", "got", doc.Version, "want", Version)
	}
	return &doc, nil
}

// Encode writes a document in YAML with a two-space indent.
func Encode(w io.Writer, doc *Document) error {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("writing YAML: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("writing YAML: %w", err)
	}
	if _, err := w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("writing YAML: %w", err)
	}
	return nil
}

// ToSnapshot converts a document to settings, filling in default values.
// The IDs of all items are zero: Merge sets them.
func ToSnapshot(doc *Document) *config.Snapshot {
	s := &config.Snapshot{
		Settings: config.Settings{Title: doc.Dashboard.Title, Timezone: doc.Dashboard.Timezone},
	}
	for _, sec := range doc.Dashboard.Sections {
		cs := config.Section{Name: sec.Name, Icon: sec.Icon}
		for _, c := range sec.Cards {
			cs.Cards = append(cs.Cards, config.Card{
				Name: c.Name, URL: c.URL, Description: c.Description, Icon: c.Icon, Color: strings.ToLower(c.Color),
			})
		}
		s.Sections = append(s.Sections, cs)
	}
	for _, name := range doc.ProbeBlocks {
		s.Blocks = append(s.Blocks, config.Block{Name: name})
	}
	for _, p := range doc.Probes {
		s.Probes = append(s.Probes, toProbe(p))
	}
	for _, c := range doc.Notifications.Channels {
		s.Channels = append(s.Channels, config.Channel{Name: c.Name, Type: c.Type, URL: c.URL})
	}
	for _, g := range doc.Notifications.Groups {
		cg := config.Group{
			Name: g.Name, Channels: g.Channels, Events: g.Events,
			RemindEvery: int(time.Duration(g.RemindEvery) / time.Second),
		}
		if g.QuietHours != nil {
			cg.QuietFrom, cg.QuietTo, cg.QuietMode = g.QuietHours.From, g.QuietHours.To, g.QuietHours.Mode
		}
		s.Groups = append(s.Groups, cg)
	}
	return s
}

func toProbe(p Probe) config.Probe {
	cp := config.Probe{
		Name: p.Name, Type: p.Type, Target: p.Target,
		IntervalS:     int(time.Duration(p.Interval) / time.Second),
		TimeoutMS:     int(time.Duration(p.Timeout) / time.Millisecond),
		FailThreshold: p.FailThreshold,
		OKThreshold:   p.OKThreshold,
		Paused:        p.Paused,
		Notify:        p.Notify,
		Block:         p.Block,
	}
	if cp.TimeoutMS == 0 {
		cp.TimeoutMS = config.DefaultTimeoutMS
	}
	if cp.FailThreshold == 0 {
		cp.FailThreshold = config.DefaultFailThreshold
	}
	if cp.OKThreshold == 0 {
		cp.OKThreshold = config.DefaultOKThreshold
	}
	degraded := int(time.Duration(p.DegradedAfter) / time.Millisecond)
	switch p.Type {
	case config.ProbeHTTP:
		h := &config.HTTPSpec{
			Method:         strings.ToUpper(p.Method),
			Headers:        p.Headers,
			SuccessCodes:   strings.Join(p.SuccessCodes.Values, ","),
			BodyContains:   p.BodyContains,
			DegradedMS:     degraded,
			MaxRedirects:   p.MaxRedirects,
			TLSSkipVerify:  p.TLSSkipVerify,
			CertWarnDays:   p.CertWarnDays,
			Domain:         p.Domain,
			DomainWarnDays: p.DomainWarnDays,
		}
		if h.Method == "" {
			h.Method = "GET"
		}
		if h.SuccessCodes == "" {
			h.SuccessCodes = config.DefaultHTTPCodes
		}
		if h.MaxRedirects == nil {
			v := config.DefaultMaxRedirects
			h.MaxRedirects = &v
		}
		if h.CertWarnDays == 0 {
			h.CertWarnDays = config.DefaultCertWarnDays
		}
		if h.Domain == "" {
			h.Domain = config.DefaultDomain
		}
		if h.DomainWarnDays == 0 {
			h.DomainWarnDays = config.DefaultDomainWarn
		}
		cp.HTTP = h
	case config.ProbeGRPC:
		g := &config.GRPCSpec{Service: p.Service, TLS: p.TLS, DegradedMS: degraded}
		for _, v := range p.SuccessCodes.Values {
			for part := range strings.SplitSeq(v, ",") {
				if part = strings.ToUpper(strings.TrimSpace(part)); part != "" {
					g.SuccessCodes = append(g.SuccessCodes, part)
				}
			}
		}
		if len(g.SuccessCodes) == 0 {
			g.SuccessCodes = []string{config.DefaultGRPCCode}
		}
		cp.GRPC = g
	}
	return cp
}

// FromSnapshot converts settings to a document. Default values are not written,
// channel URLs with a token are masked.
func FromSnapshot(s *config.Snapshot) *Document {
	doc := &Document{
		Version:   Version,
		Dashboard: Dashboard{Title: s.Settings.Title, Timezone: s.Settings.Timezone},
	}
	for _, sec := range s.Sections {
		ds := Section{Name: sec.Name, Icon: sec.Icon}
		for _, c := range sec.Cards {
			ds.Cards = append(ds.Cards, Card{Name: c.Name, URL: c.URL, Description: c.Description, Icon: c.Icon, Color: c.Color})
		}
		doc.Dashboard.Sections = append(doc.Dashboard.Sections, ds)
	}
	for _, b := range s.Blocks {
		doc.ProbeBlocks = append(doc.ProbeBlocks, b.Name)
	}
	for _, p := range s.Probes {
		doc.Probes = append(doc.Probes, fromProbe(p))
	}
	for _, c := range s.Channels {
		doc.Notifications.Channels = append(doc.Notifications.Channels,
			Channel{Name: c.Name, Type: c.Type, URL: config.MaskURL(c.URL)})
	}
	for _, g := range s.Groups {
		dg := Group{
			Name: g.Name, Channels: g.Channels, Events: g.Events,
			RemindEvery: Duration(time.Duration(g.RemindEvery) * time.Second),
		}
		if dg.Channels == nil {
			dg.Channels = []string{}
		}
		if g.QuietFrom != "" || g.QuietTo != "" || g.QuietMode != "" {
			dg.QuietHours = &QuietHours{From: g.QuietFrom, To: g.QuietTo, Mode: g.QuietMode}
		}
		doc.Notifications.Groups = append(doc.Notifications.Groups, dg)
	}
	return doc
}

func fromProbe(p config.Probe) Probe {
	dp := Probe{
		Name: p.Name, Type: p.Type, Target: p.Target,
		Interval: Duration(time.Duration(p.IntervalS) * time.Second),
		Paused:   p.Paused,
		Notify:   p.Notify,
		Block:    p.Block,
	}
	if p.TimeoutMS != config.DefaultTimeoutMS {
		dp.Timeout = Duration(time.Duration(p.TimeoutMS) * time.Millisecond)
	}
	if p.FailThreshold != config.DefaultFailThreshold {
		dp.FailThreshold = p.FailThreshold
	}
	if p.OKThreshold != config.DefaultOKThreshold {
		dp.OKThreshold = p.OKThreshold
	}
	if h := p.HTTP; h != nil {
		if h.Method != "GET" {
			dp.Method = h.Method
		}
		dp.Headers = h.Headers
		if h.SuccessCodes != config.DefaultHTTPCodes {
			dp.SuccessCodes = Codes{Values: []string{h.SuccessCodes}}
		}
		dp.BodyContains = h.BodyContains
		dp.DegradedAfter = Duration(time.Duration(h.DegradedMS) * time.Millisecond)
		if h.MaxRedirects != nil && *h.MaxRedirects != config.DefaultMaxRedirects {
			v := *h.MaxRedirects
			dp.MaxRedirects = &v
		}
		dp.TLSSkipVerify = h.TLSSkipVerify
		if h.CertWarnDays != config.DefaultCertWarnDays {
			dp.CertWarnDays = h.CertWarnDays
		}
		if h.Domain != config.DefaultDomain {
			dp.Domain = h.Domain
		}
		if h.DomainWarnDays != config.DefaultDomainWarn {
			dp.DomainWarnDays = h.DomainWarnDays
		}
	}
	if g := p.GRPC; g != nil {
		dp.Service = g.Service
		dp.TLS = g.TLS
		if len(g.SuccessCodes) != 1 || g.SuccessCodes[0] != config.DefaultGRPCCode {
			dp.SuccessCodes = Codes{Values: g.SuccessCodes, List: true}
		}
		dp.DegradedAfter = Duration(time.Duration(g.DegradedMS) * time.Millisecond)
	}
	return dp
}
