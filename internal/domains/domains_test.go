package domains

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/store"
)

func TestRegistered(t *testing.T) {
	tests := []struct{ host, want string }{
		{"jellyfin.example.com", "example.com"}, {"example.com", "example.com"}, {"A.B.Example.CO.UK.", "example.co.uk"},
		{"nas.me.duckdns.org", "duckdns.org"}, {"пример.рф", "xn--e1afmkfd.xn--p1ai"}, {"site.org:8443", "site.org"},
		// Local network: never sent out.
		{"192.168.1.20", ""}, {"192.168.1.20:9090", ""}, {"8.8.8.8", ""}, {"[fe80::1]", ""}, {"::1", ""}, {"[fd00::1]:443", ""},
		{"nas", ""}, {"nas:8080", ""}, {"nas.lan", ""}, {"jellyfin.home.lan", ""}, {"printer.local", ""}, {"nas.home.arpa", ""},
		{"app.localhost", ""}, {"db.internal", ""}, {"nas.home", ""}, {"nas.myhouse", ""}, {"com", ""}, {"co.uk", ""}, {"", ""}, {"a b.com", ""},
	}
	for _, tt := range tests {
		got, ok := Registered(tt.host)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("Registered(%q) = %q, %v, нужно %q", tt.host, got, ok, tt.want)
		}
	}
}

func httpProbe(name, target, domain string) config.Probe {
	return config.Probe{Name: name, Type: config.ProbeHTTP, Target: target, HTTP: &config.HTTPSpec{Domain: domain}}
}

func TestWanted(t *testing.T) {
	s := &config.Snapshot{Probes: []config.Probe{
		httpProbe("a", "https://a.example.org/x", "auto"), httpProbe("b", "https://b.example.org:8443", "auto"),
		httpProbe("c", "https://c.example.net", "off"), httpProbe("d", "https://d.example.net", ""),
		httpProbe("e", "http://192.168.1.2", "auto"), httpProbe("f", "http://nas.lan", "auto"),
		httpProbe("g", "http://nas.lan", "www.example.com"), httpProbe("h", "http://nas.lan", "nas.lan"),
		{Name: "i", Type: config.ProbeGRPC, Target: "grpc.example.net:50051", GRPC: &config.GRPCSpec{}},
	}}
	if got := Wanted(s); !slices.Equal(got, []string{"example.com", "example.org"}) {
		t.Errorf("домены %v", got)
	}
	s.Settings.DomainCheckOff = true
	if got := Wanted(s); len(got) != 0 {
		t.Errorf("проверка выключена, а домены %v", got)
	}
}

func TestParseWhois(t *testing.T) {
	tests := []struct{ name, text, want string }{
		{"ru", "domain:        EXAMPLE.RU\npaid-till:     2027-01-10T21:00:00Z\nfree-date:     2027-02-11\n", "2027-01-10"},
		{"gtld", "   Registry Expiry Date: 2027-08-13T04:00:00Z\r\n", "2027-08-13"},
		{"rs", "Expiration date: 17.04.2027 14:41:33\n", "2027-04-17"},
		{"fi", "expires............: 1.9.2027 00:00:00\n", "2027-09-01"},
		{"br", "expires:     20270305\n", "2027-03-05"},
		{"jp", "[Expires on]                    2027/03/31\n", ""},
		{"uk", "        Expiry date:  14-Feb-2027\n", "2027-02-14"},
		{"пояс", "Expiry Date: 2027-01-02 01:00:00 (UTC+8)\n", "2027-01-02"},
		{"не найден", "No match for domain\nLast update: 2026-01-01\n", ""},
		{"мусор", "expires: soon\n", ""},
	}
	for _, tt := range tests {
		got, ok := parseWhois(tt.text)
		if s := got.Format(time.DateOnly); ok != (tt.want != "") || (ok && s != tt.want) {
			t.Errorf("%s: %s, %v, нужно %q", tt.name, s, ok, tt.want)
		}
	}
}

// registry is a fake IANA, RDAP and WHOIS. It records all requests.
type registry struct {
	*Client
	asked []string
}

func newRegistry(t *testing.T) *registry {
	t.Helper()
	r := &registry{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/dns.json":
			_, _ = io.WriteString(w, `{"services":[[["com","org"],["`+srv.URL+`/rdap"]],[["bad"],[]]]}`)
		case "/rdap/domain/good.com":
			r.asked = append(r.asked, "rdap good.com")
			_, _ = io.WriteString(w, `{"events":[{"eventAction":"registration","eventDate":"2001-01-01T00:00:00Z"},
				{"eventAction":"expiration","eventDate":"2027-03-04T05:06:07Z"}]}`)
		case "/rdap/domain/nodate.org":
			r.asked = append(r.asked, "rdap nodate.org")
			_, _ = io.WriteString(w, `{"events":[]}`)
		case "/rdap/domain/limited.org":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			http.NotFound(w, q)
		}
	}))
	t.Cleanup(srv.Close)
	answers := map[string]string{
		"whois.iana.org ru":             "refer: whois.tcinet.ru\n",
		"whois.iana.org org":            "whois:        whois.registry.org\n",
		"whois.iana.org su":             "whois: 192.168.1.1\n", // a spoofed response does not lead into the local network
		"whois.tcinet.ru good.ru":       "paid-till: 2027-05-06T00:00:00Z\n",
		"whois.registry.org nodate.org": "Registry Expiry Date: 2027-07-08T00:00:00Z\n",
	}
	r.Client = &Client{HTTP: srv.Client(), BootstrapURL: srv.URL + "/dns.json", WhoisRoot: defaultWhois,
		Dial: func(_ context.Context, server string) (net.Conn, error) {
			client, remote := net.Pipe()
			go func() {
				defer remote.Close()
				line, _ := bufio.NewReader(remote).ReadString('\n')
				_, _ = io.WriteString(remote, answers[server+" "+strings.TrimSpace(line)])
			}()
			r.asked = append(r.asked, "whois "+server)
			return client, nil
		}}
	return r
}

func TestExpires(t *testing.T) {
	tests := []struct{ domain, want, source, err string }{
		{"good.com", "2027-03-04", SourceRDAP, ""},
		{"good.ru", "2027-05-06", SourceWHOIS, ""},
		{"nodate.org", "2027-07-08", SourceWHOIS, ""},
		{"gone.com", "", SourceRDAP, "not found"},
		{"limited.org", "", SourceWHOIS, "status 429"},
		{"old.su", "", SourceWHOIS, "the zone has no server"},
	}
	for _, tt := range tests {
		t.Run(tt.domain, func(t *testing.T) {
			r := newRegistry(t)
			ctx := context.Background()
			b, err := r.Bootstrap(ctx)
			if err != nil {
				t.Fatal(err)
			}
			got, source, err := r.Expires(ctx, b, tt.domain)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("ошибка %v", err)
				}
			} else if err != nil || got.Format(time.DateOnly) != tt.want {
				t.Fatalf("%v, %v", got, err)
			}
			if source != tt.source {
				t.Errorf("источник %q", source)
			}
			if slices.Contains(r.asked, "whois 192.168.1.1") {
				t.Error("запрос ушёл в локальную сеть")
			}
		})
	}
}

// fakeLookup counts requests to registries.
type fakeLookup struct {
	asked   []string
	offline bool
	until   time.Time
	err     error
}

func (f *fakeLookup) Bootstrap(context.Context) (Bootstrap, error) {
	if f.offline {
		return nil, ErrOffline
	}
	return Bootstrap{}, nil
}

func (f *fakeLookup) Expires(_ context.Context, _ Bootstrap, domain string) (time.Time, string, error) {
	f.asked = append(f.asked, domain)
	return f.until, SourceRDAP, f.err
}

func TestChecker(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	clk := clock.NewFake(time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC))
	snap := &config.Snapshot{Probes: []config.Probe{
		httpProbe("a", "https://a.example.org", "auto"), httpProbe("b", "https://b.example.org", "auto"),
		httpProbe("nas", "http://192.168.1.2", "auto"), httpProbe("lan", "http://nas.lan", "auto"),
	}}
	look := &fakeLookup{until: clk.Now().AddDate(0, 0, 200)}
	c := NewChecker(Options{Store: st, Config: func() *config.Snapshot { return snap }, Lookup: look, Clock: clk,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	step := func(name string, wantAsked int, check func(d []store.Domain) bool) {
		t.Helper()
		look.asked = nil
		if err := c.Check(ctx); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d, err := st.Domains(ctx)
		if err != nil || len(look.asked) != wantAsked || !check(d) {
			t.Errorf("%s: запросы %v, домены %+v, %v", name, look.asked, d, err)
		}
	}
	known := func(d []store.Domain) bool { return len(d) == 1 && d[0].ExpiresAt != nil }

	look.offline = true
	step("нет интернета", 0, func(d []store.Domain) bool { return len(d) == 1 && d[0].CheckedAt == nil && d[0].LastError != "" })
	look.offline = false
	step("связь появилась: один запрос на две пробы", 1, func(d []store.Domain) bool { return known(d) && d[0].LastError == "" })
	clk.Advance(23 * time.Hour)
	step("сутки не прошли", 0, known)
	clk.Advance(time.Hour)
	look.err = errors.New("реестр не отвечает")
	step("сбой реестра не стирает дату", 1, func(d []store.Domain) bool { return known(d) && d[0].LastError != "" })
	step("после сбоя ждём сутки", 0, known)
	snap.Settings.DomainCheckOff = true
	clk.Advance(48 * time.Hour)
	step("выключено в настройках", 0, known)
	snap.Settings.DomainCheckOff = false
	snap.Probes = snap.Probes[2:]
	step("домен больше не нужен", 0, func(d []store.Domain) bool { return len(d) == 0 })
}
