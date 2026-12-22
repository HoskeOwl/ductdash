// Package domains tracks domain registration expiry: once a day it queries the registry
// over RDAP, or over WHOIS if the zone has no RDAP. Local network addresses are never sent out.
package domains

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

	"github.com/HoskeOwl/ductdash/internal/config"
)

// auto means the domain is taken from the probe address.
const auto = "auto"

// localZones are the zones that do not exist in public DNS.
var localZones = []string{"lan", "local", "localhost", "home", "home.arpa", "internal", "intranet", "corp", "private",
	"test", "example", "invalid", "onion"}

// Registered reduces a host name to the registered domain: jellyfin.example.com → example.com.
// ok=false for IP addresses, local names and anything not in the list of public zones.
func Registered(host string) (domain string, ok bool) {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return "", false
	}
	host, err := idna.Lookup.ToASCII(host)
	if err != nil || !strings.Contains(host, ".") {
		return "", false
	}
	host = strings.ToLower(host)
	for _, z := range localZones {
		if strings.HasSuffix(host, "."+z) {
			return "", false
		}
	}
	// Private zones like duckdns.org are in the list, but what is registered in the registry is duckdns.org itself.
	zone, icann := publicsuffix.PublicSuffix(host)
	for !icann {
		_, rest, dot := strings.Cut(zone, ".")
		if !dot {
			return "", false // there is no such zone on the internet
		}
		zone, icann = publicsuffix.PublicSuffix(rest)
	}
	name, found := strings.CutSuffix(host, "."+zone)
	if !found || name == "" {
		return "", false
	}
	return name[strings.LastIndexByte(name, '.')+1:] + "." + zone, true
}

// ForProbe returns the domain whose expiry should be checked for the probe. ok=false means there is nothing to check.
func ForProbe(p config.Probe) (domain string, ok bool) {
	if p.HTTP == nil {
		return "", false
	}
	switch d := p.HTTP.Domain; d {
	case "", config.DefaultDomain:
		return "", false
	case auto:
		u, err := url.Parse(p.Target)
		if err != nil {
			return "", false
		}
		return Registered(u.Hostname())
	default:
		return Registered(d)
	}
}

// WarnDays returns how many days ahead the first warning about the probe domain comes.
func WarnDays(p config.Probe, st config.Settings) int {
	if p.HTTP != nil && p.HTTP.DomainWarnDays > 0 {
		return p.HTTP.DomainWarnDays
	}
	return st.DomainWarn()
}

// Wanted returns the domains of all probes without duplicates. Empty if the check is turned off in the settings.
func Wanted(s *config.Snapshot) []string {
	if s.Settings.DomainCheckOff {
		return nil
	}
	var out []string
	for _, p := range s.Probes {
		if d, ok := ForProbe(p); ok && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}
