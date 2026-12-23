package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/yamlio"
)

type pinger struct{ err error }

func (p pinger) Ping(context.Context) error { return p.err }

// newServer starts a server on a temporary database with the cards from testdata/mockup.yaml.
func newServer(t *testing.T, withCards bool, theme string) (*httptest.Server, icons.Dir) {
	t.Helper()
	fixture := ""
	if withCards {
		fixture = "testdata/mockup.yaml"
	}
	e := newEnv(t, fixture, theme)
	return e.srv, e.icons
}

// env is a server with a probe tracker and a fake clock.
type env struct {
	srv      *httptest.Server
	icons    icons.Dir
	tracker  *state.Tracker
	clk      *clock.Fake
	snap     *config.Snapshot
	st       *store.Store
	cfg      *config.Holder
	sent     *sentMessages
	chats    *fakeChats
	cleanups int
	bg       sync.WaitGroup // background jobs of the admin panel
}

// newEnv starts a server on a temporary database with settings from YAML (empty means no settings).
func newEnv(t *testing.T, fixture, theme string, change ...func(*Options)) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if fixture != "" {
		f, err := os.Open(fixture)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		doc, err := yamlio.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := yamlio.Import(ctx, st, doc, yamlio.ModeReplace); err != nil {
			t.Fatal(err)
		}
	}
	if theme != "" {
		if _, err := st.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
			cur.Settings.Theme = theme
			return cur, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.NewHolder(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	idir := icons.NewDir(dir)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	clk := clock.NewFake(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	tr := state.NewTracker(log)
	tr.Init(cfg.Get().Probes, nil, clk.Now())
	e := &env{icons: idir, tracker: tr, clk: clk, snap: cfg.Get(), st: st, cfg: cfg, sent: &sentMessages{}, chats: &fakeChats{}}
	cfg.OnChange(func(s *config.Snapshot) { tr.Sync(s.Probes, clk.Now()) })
	o := Options{
		Version: "v9.8.7-test",
		DB:      st, Config: cfg, Icons: idir, Log: log, Clock: clk, Tracker: tr, Alerts: st, Stats: st,
		Admin: AdminOptions{Store: st, Notifier: e.sent, Chats: e.chats, TempDir: dir, WakeOutbox: func() {}, Cleanup: func() { e.cleanups++ },
			Getenv:    func(string) string { return "" },
			NewProber: func(config.Probe) (probe.Prober, error) { return fixedProber{}, nil },
			Go:        func(fn func(context.Context)) { e.bg.Go(func() { fn(ctx) }) }},
	}
	for _, fn := range change {
		fn(&o)
	}
	h, err := NewHandler(o)
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(h)
	t.Cleanup(func() { e.srv.Close(); e.bg.Wait() })
	return e
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func get(t *testing.T, url string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestDashboard(t *testing.T) {
	srv, _ := newServer(t, true, config.ThemeDark)
	tests := []struct {
		name    string
		hdr     map[string]string
		want    []string
		notWant []string
	}{
		{
			name: "десктоп, тема из настроек",
			want: []string{`data-theme="dark"`, `data-view="desktop"`, "data-view-guess", `class="grid"`,
				"Thursday, 17 December", `<a class="cover" href="https://example.com" target="_blank" rel="noopener">Nextcloud</a>`,
				`style="background: #a1dbff; color: #17172b"`, `aria-pressed="true">Dark`},
			notWant: []string{"<details", "need attention"},
		},
		{
			name:    "cookie hw_theme и hw_view",
			hdr:     map[string]string{"Cookie": "hw_theme=light; hw_view=mobile"},
			want:    []string{`data-theme="light"`, `data-view="mobile"`, `<details class="group-m" open>`, `class="tabbar"`, `value="dark" data-toggle-theme data-dark="Dark" data-light="Light">Dark`},
			notWant: []string{"data-view-guess", `class="grid"`},
		},
		{
			name: "Sec-CH-UA-Mobile",
			hdr:  map[string]string{"Sec-CH-UA-Mobile": "?1"},
			want: []string{`data-view="mobile"`, "data-view-guess"},
		},
		{
			name: "Mobi в User-Agent",
			hdr:  map[string]string{"User-Agent": "Mozilla/5.0 (iPhone) Mobile/15E148"},
			want: []string{`data-view="mobile"`},
		},
		{
			name: "подсказка важнее User-Agent",
			hdr:  map[string]string{"User-Agent": "Mobi", "Sec-CH-UA-Mobile": "?0"},
			want: []string{`data-view="desktop"`},
		},
		{
			name:    "мусор в cookie",
			hdr:     map[string]string{"Cookie": "hw_theme=pink; hw_view=tv"},
			want:    []string{`data-theme="dark"`, `data-view="desktop"`, "data-view-guess"},
			notWant: []string{"pink", "tv"},
		},
		{
			name:    "htmx получает только содержимое",
			hdr:     map[string]string{"HX-Request": "true"},
			want:    []string{"<title>Homepage</title>", `class="grid"`, `hx-swap-oob="true"`},
			notWant: []string{"<html", "<head>"},
		},
		{
			name: "восстановление истории htmx — страница целиком",
			hdr:  map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"},
			want: []string{"<html"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := get(t, srv.URL+"/", tt.hdr)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("статус %d", resp.StatusCode)
			}
			for _, w := range tt.want {
				if !strings.Contains(body, w) {
					t.Errorf("нет %q", w)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(body, w) {
					t.Errorf("лишнее %q", w)
				}
			}
			if v := resp.Header.Get("Vary"); !strings.Contains(v, "Cookie") || !strings.Contains(v, "Sec-CH-UA-Mobile") {
				t.Errorf("Vary = %q", v)
			}
			if resp.Header.Get("Accept-CH") != "Sec-CH-UA-Mobile" {
				t.Errorf("нет Accept-CH")
			}
		})
	}
}

func TestDashboardEmpty(t *testing.T) {
	srv, _ := newServer(t, false, "")
	for _, view := range []string{"desktop", "mobile"} {
		_, body := get(t, srv.URL+"/", map[string]string{"Cookie": "hw_view=" + view})
		for _, w := range []string{"Add your first card", `href="/admin/cards/new"`, "Upload YAML", `data-theme="auto"`} {
			if !strings.Contains(body, w) {
				t.Errorf("%s: нет %q", view, w)
			}
		}
	}
}

func TestViewParam(t *testing.T) {
	srv, _ := newServer(t, false, "")
	tests := []struct {
		url, location, cookie string
	}{
		{"/?view=mobile", "/", "hw_view=mobile"},
		{"/?view=desktop&x=1", "/?x=1", "hw_view=desktop"},
		{"/?view=tv", "/", ""},
	}
	for _, tt := range tests {
		resp, _ := get(t, srv.URL+tt.url, nil)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != tt.location {
			t.Errorf("%s: %d %q", tt.url, resp.StatusCode, resp.Header.Get("Location"))
		}
		if got := resp.Header.Get("Set-Cookie"); !strings.HasPrefix(got, tt.cookie) || (tt.cookie == "" && got != "") {
			t.Errorf("%s: Set-Cookie %q", tt.url, got)
		}
	}
}

func TestPrefs(t *testing.T) {
	srv, _ := newServer(t, false, "")
	tests := []struct {
		name, body string
		fetch      bool
		status     int
		location   string
		cookie     string
	}{
		{"форма без JS", "theme=light&back=/", false, http.StatusSeeOther, "/", "hw_theme=light"},
		{"скрипт", "theme=auto", true, http.StatusNoContent, "", "hw_theme=auto"},
		{"вариант", "view=mobile", true, http.StatusNoContent, "", "hw_view=mobile"},
		{"чужой адрес возврата", "theme=dark&back=//evil.example", false, http.StatusSeeOther, "/", "hw_theme=dark"},
		{"адрес возврата со схемой", "theme=dark&back=https://evil.example", false, http.StatusSeeOther, "/", "hw_theme=dark"},
		{"неизвестная тема", "theme=pink", false, http.StatusBadRequest, "", ""},
		{"пусто", "", false, http.StatusBadRequest, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/prefs", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if tt.fetch {
				req.Header.Set("X-HW-Fetch", "1")
			}
			resp, err := noRedirect.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tt.status || resp.Header.Get("Location") != tt.location {
				t.Errorf("ответ %d %q", resp.StatusCode, resp.Header.Get("Location"))
			}
			if got := resp.Header.Get("Set-Cookie"); !strings.HasPrefix(got, tt.cookie) || (tt.cookie == "" && got != "") {
				t.Errorf("Set-Cookie %q", got)
			}
		})
	}
}

func TestStaticAndIcons(t *testing.T) {
	srv, idir := newServer(t, false, "")
	if err := os.MkdirAll(string(idir), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(string(idir), "card-1.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(string(idir), "secret.txt"), []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}

	_, page := get(t, srv.URL+"/", nil)
	i := strings.Index(page, "/static/css/app.css?v=")
	if i < 0 {
		t.Fatal("нет ссылки на app.css с версией")
	}
	cssURL := page[i : i+strings.IndexByte(page[i:], '"')]
	resp, _ := get(t, srv.URL+cssURL, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") || resp.Header.Get("ETag") == "" {
		t.Errorf("app.css: %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	resp, _ = get(t, srv.URL+cssURL, map[string]string{"If-None-Match": resp.Header.Get("ETag")})
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("повторный запрос с ETag: %d", resp.StatusCode)
	}

	tests := []struct {
		path   string
		status int
	}{
		{"/static/js/htmx.min.js", http.StatusOK},
		{"/static/fonts/golos-text-cyrillic-400-normal.woff2", http.StatusOK},
		{"/static/img/pattern-dark.svg", http.StatusOK},
		{"/static/img/pattern-light.svg", http.StatusOK},
		{"/static/", http.StatusNotFound},
		{"/static/css/", http.StatusNotFound},
		{"/static/../web.go", http.StatusNotFound},
		{"/icons/card-1.svg", http.StatusOK},
		{"/icons/card-2.svg", http.StatusNotFound},
		{"/icons/secret.txt", http.StatusNotFound},
		{"/icons/..%2Fductdash.db", http.StatusNotFound},
		{"/nope", http.StatusNotFound},
	}
	for _, tt := range tests {
		resp, _ := get(t, srv.URL+tt.path, nil)
		if resp.StatusCode != tt.status {
			t.Errorf("%s: статус %d, ожидался %d", tt.path, resp.StatusCode, tt.status)
		}
	}
	resp, _ = get(t, srv.URL+"/icons/card-1.svg", nil)
	if resp.Header.Get("Content-Security-Policy") != "default-src 'none'; style-src 'unsafe-inline'" ||
		resp.Header.Get("Content-Type") != "image/svg+xml" || resp.Header.Get("ETag") == "" {
		t.Errorf("заголовки SVG: %v", resp.Header)
	}
	_, body := get(t, srv.URL+"/nope", nil)
	if !strings.Contains(body, "Page not found") {
		t.Error("404 без страницы")
	}
}

func TestHealthz(t *testing.T) {
	tests := []struct {
		err    error
		status int
		body   string
	}{
		{nil, http.StatusOK, `"ok"`},
		{errors.New("disk I/O error"), http.StatusServiceUnavailable, "database unavailable"},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		healthz(pinger{tt.err}, nil)(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.body) {
			t.Errorf("healthz(%v) = %d %s", tt.err, rec.Code, rec.Body)
		}
	}
}

// TestFavicon checks that the site icons from the page markup are served with the right type.
func TestFavicon(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	_, page := get(t, e.srv.URL+"/", nil)
	for name, want := range map[string]string{"favicon.svg": "image/svg+xml", "favicon-32.png": "image/png", "apple-touch-icon.png": "image/png"} {
		_, rest, ok := strings.Cut(page, `href="/static/`+name)
		if !ok {
			t.Errorf("на странице нет %s", name)
			continue
		}
		query, _, _ := strings.Cut(rest, `"`)
		resp, body := get(t, e.srv.URL+"/static/"+name+query, nil)
		wantStatus(t, resp, body, http.StatusOK)
		if got := resp.Header.Get("Content-Type"); got != want {
			t.Errorf("%s: Content-Type %q, нужен %q", name, got, want)
		}
	}
}
