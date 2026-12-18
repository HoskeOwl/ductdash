// Package domains следит за сроком регистрации доменов: раз в сутки спрашивает реестр
// по RDAP, а если у зоны его нет — по WHOIS. Адреса локальной сети наружу не уходят.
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

// auto — домен берётся из адреса пробы.
const auto = "auto"

// localZones — зоны, которых нет в публичном DNS.
var localZones = []string{"lan", "local", "localhost", "home", "home.arpa", "internal", "intranet", "corp", "private",
	"test", "example", "invalid", "onion"}

// Registered сводит имя узла к зарегистрированному домену: jellyfin.example.com → example.com.
// ok=false для IP-адресов, локальных имён и всего, чего нет в списке публичных зон.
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
	// Частные зоны вроде duckdns.org есть в списке, но в реестре зарегистрирован сам duckdns.org.
	zone, icann := publicsuffix.PublicSuffix(host)
	for !icann {
		_, rest, dot := strings.Cut(zone, ".")
		if !dot {
			return "", false // такой зоны в интернете нет
		}
		zone, icann = publicsuffix.PublicSuffix(rest)
	}
	name, found := strings.CutSuffix(host, "."+zone)
	if !found || name == "" {
		return "", false
	}
	return name[strings.LastIndexByte(name, '.')+1:] + "." + zone, true
}

// ForProbe возвращает домен, срок которого нужно проверять для пробы. ok=false — проверять нечего.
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

// WarnDays возвращает, за сколько дней первое предупреждение о домене пробы.
func WarnDays(p config.Probe, st config.Settings) int {
	if p.HTTP != nil && p.HTTP.DomainWarnDays > 0 {
		return p.HTTP.DomainWarnDays
	}
	return st.DomainWarn()
}

// Wanted возвращает домены всех проб без повторов. Пусто, если проверка выключена в настройках.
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
