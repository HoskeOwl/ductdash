package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/web/admin"
)

const (
	adminPass = "test-admin-password"
	viewPass  = "test-view-password"
)

// With the race detector a hash of the real strength takes seconds.
func TestMain(m *testing.M) {
	admin.HashIter = 1000
	os.Exit(m.Run())
}

func session(t *testing.T, resp *http.Response) string {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == "hw_session" {
			if c.Path != "/" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Errorf("cookie: %+v", c)
			}
			return "hw_session=" + c.Value
		}
	}
	t.Fatal("нет cookie входа")
	return ""
}

// lock sets both passwords and returns the admin cookie.
func (e *env) lock(t *testing.T) string {
	t.Helper()
	resp, body := e.post(t, "/admin/settings/password", url.Values{"password": {adminPass}, "password2": {adminPass}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	adm := session(t, resp)
	resp, body = e.post(t, "/admin/settings/view-password", url.Values{"view_password": {viewPass}, "view_password2": {viewPass}}, "Cookie", adm)
	wantStatus(t, resp, body, http.StatusSeeOther)
	return adm
}

func (e *env) signIn(t *testing.T, password string) string {
	t.Helper()
	resp, body := e.post(t, "/login", url.Values{"password": {password}, "back": {"/status"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	if to := resp.Header.Get("Location"); to != "/status" {
		t.Errorf("после входа %q", to)
	}
	return session(t, resp)
}

func TestViewPasswordAccess(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	adm := e.lock(t)
	viewer, byAdmin := e.signIn(t, viewPass), e.signIn(t, adminPass)
	if err := os.MkdirAll(filepath.Dir(mustIcon(t, e)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mustIcon(t, e), []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(e.probeID(t, "Vaultwarden"), 10)
	const login = "/login?back="
	tests := []struct {
		path                    string
		anonymous, viewer, full int
		to                      string // where a request without a login goes
	}{
		{"/", 303, 200, 200, login + "%2F"},
		{"/status", 303, 200, 200, login + "%2Fstatus"},
		{"/probes/" + id + "?all=1", 303, 200, 200, login + "%2Fprobes%2F" + id + "%3Fall%3D1"},
		{"/nope", 303, 404, 404, login + "%2Fnope"},
		{"/fragments/probes/" + id, 401, 200, 200, ""},
		{"/api/v1/status", 401, 200, 200, ""},
		{"/icons/card-1.svg", 401, 200, 200, ""},
		{"/healthz", 200, 200, 200, ""},
		{"/health", 200, 200, 200, ""},
		{"/static/css/app.css", 200, 200, 200, ""},
		{"/login", 200, 303, 303, ""},
		{"/admin", 303, 303, 200, "/admin/login?back=%2Fadmin"},
		{"/admin/export", 303, 303, 200, "/admin/login?back=%2Fadmin%2Fexport"},
		{"/admin/backup", 303, 303, 200, "/admin/login?back=%2Fadmin%2Fbackup"},
		{"/admin/probes/" + id, 303, 303, 200, "/admin/login?back=%2Fadmin%2Fprobes%2F" + id},
	}
	for _, tt := range tests {
		for _, who := range []struct {
			name, cookie string
			want         int
		}{{"без входа", "", tt.anonymous}, {"просмотр", viewer, tt.viewer}, {"админ", adm, tt.full}, {"админ через /login", byAdmin, tt.full}} {
			resp, body := get(t, e.srv.URL+tt.path, map[string]string{"Cookie": who.cookie})
			if resp.StatusCode != who.want {
				t.Errorf("%s, %s: код %d, нужен %d", tt.path, who.name, resp.StatusCode, who.want)
			}
			if who.cookie != "" {
				continue
			}
			if tt.to != "" && resp.Header.Get("Location") != tt.to {
				t.Errorf("%s ведёт на %s", tt.path, resp.Header.Get("Location"))
			}
			if tt.anonymous != 200 && strings.Contains(body, "Vaultwarden") {
				t.Errorf("%s: данные видны без входа", tt.path)
			}
		}
	}

	// A viewer cannot change anything, whatever is sent.
	for _, p := range []string{"/admin/sections", "/admin/probes/" + id + "/pause", "/admin/probes/" + id + "/check", "/admin/probes/" + id + "/delete",
		"/admin/settings", "/admin/settings/password", "/admin/settings/view-password"} {
		resp, body := e.post(t, p, url.Values{"name": {"Чужое"}, "action": {"remove"}}, "Cookie", viewer)
		wantStatus(t, resp, body, http.StatusSeeOther)
		if resp.Header.Get("Location") != "/admin/login" {
			t.Errorf("%s ведёт на %s", p, resp.Header.Get("Location"))
		}
	}
	s := e.cfg.Get()
	if s.Settings.PasswordHash == "" || s.Settings.ViewPasswordHash == "" || len(s.Probes) != len(e.snap.Probes) || len(s.Sections) != len(e.snap.Sections) {
		t.Error("просмотр изменил настройки")
	}

	// htmx opens the sign-in page as a whole.
	resp, body := get(t, e.srv.URL+"/status", map[string]string{"HX-Request": "true"})
	wantStatus(t, resp, body, http.StatusNoContent)
	if to := resp.Header.Get("HX-Redirect"); to != login+"%2Fstatus" {
		t.Errorf("HX-Redirect %q", to)
	}
	// The sign-in pages never show the menu with the number of problems.
	for _, p := range []string{"/login", "/admin/login"} {
		if _, body := get(t, e.srv.URL+p, map[string]string{"HX-Request": "true"}); strings.Contains(body, "<nav") || !strings.Contains(body, `action="`+p+`"`) {
			t.Errorf("%s: %s", p, body)
		}
	}
}

// /health is open with a viewing password and gives away only numbers.
func TestHealth(t *testing.T) {
	db := &pinger{}
	e := newEnv(t, "testdata/status.yaml", "", func(o *Options) { o.DB = db })
	e.lock(t)
	check := func(code int, want string) {
		t.Helper()
		resp, body := get(t, e.srv.URL+"/health", nil)
		wantStatus(t, resp, body, code)
		if strings.TrimSpace(body) != want {
			t.Errorf("ответ %s, нужен %s", body, want)
		}
	}
	check(200, `{"status":"ok","probes":{"total":13,"up":0,"degraded":0,"down":0,"paused":1,"unknown":12}}`)
	e.feed(t, "Paperless", "o")
	e.feed(t, "Nextcloud", "sss")
	check(200, `{"status":"degraded","probes":{"total":13,"up":1,"degraded":1,"down":0,"paused":1,"unknown":10}}`)
	e.feed(t, "Vaultwarden", "offf")
	check(200, `{"status":"down","probes":{"total":13,"up":1,"degraded":1,"down":1,"paused":1,"unknown":9}}`)
	db.err = errors.New("closed")
	check(503, `{"error":"database unavailable","status":"error"}`)
}

func mustIcon(t *testing.T, e *env) string {
	t.Helper()
	p, ok := e.icons.Path("card-1.svg")
	if !ok {
		t.Fatal("путь иконки")
	}
	return p
}

// A viewer sees the pages without links to the admin panel, except the menu item that leads to its sign-in page.
func TestViewPasswordReadOnly(t *testing.T) {
	for _, fixture := range []string{"testdata/status.yaml", ""} {
		e := newEnv(t, fixture, "")
		paths := []string{"/", "/status"}
		if fixture != "" {
			paths = append(paths, "/probes/"+strconv.FormatInt(e.probeID(t, "Vaultwarden"), 10))
		}
		adm := e.lock(t)
		viewer := e.signIn(t, viewPass)
		for _, view := range []string{"desktop", "mobile"} {
			for _, p := range paths {
				links := func(cookie string) int {
					resp, body := get(t, e.srv.URL+p, map[string]string{"Cookie": cookie + "; hw_view=" + view})
					wantStatus(t, resp, body, http.StatusOK)
					return strings.Count(body, `"/admin`)
				}
				if n := links(viewer); n != 1 {
					t.Errorf("%s (%s): ссылок в админку %d, нужна одна", p, view, n)
				}
				if n := links(adm); n < 2 && !(p == "/" && view == "mobile") {
					t.Errorf("%s (%s): у админа пропали кнопки", p, view)
				}
			}
		}
	}
}

func TestViewLogin(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	// Until the password is set, there is nothing to sign in to.
	resp, body := get(t, e.srv.URL+"/login?back=/status", nil)
	wantStatus(t, resp, body, http.StatusSeeOther)
	e.lock(t)

	resp, body = e.post(t, "/login", url.Values{"password": {"nope"}, "back": {"/status"}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Wrong password. Try again.", `name="back" value="/status"`, "Enter the viewing password or the admin password")
	resp, body = e.post(t, "/login", url.Values{"password": {viewPass}}, "Origin", "http://evil.example")
	wantStatus(t, resp, body, http.StatusForbidden)
	// The viewing password does not open the admin panel.
	resp, body = e.post(t, "/admin/login", url.Values{"password": {viewPass}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	if strings.Contains(body, "are open without a password") {
		t.Error("вход в админку обещает открытый просмотр")
	}

	for back, want := range map[string]string{"": "/", "/probes/1?all=1": "/probes/1?all=1", "//evil.example": "/", "https://evil.example/": "/",
		"/\\evil.example": "/", "/\t/evil.example": "/", "/login": "/", "/login?back=/": "/"} {
		resp, body = e.post(t, "/login", url.Values{"password": {viewPass}, "back": {back}})
		wantStatus(t, resp, body, http.StatusSeeOther)
		if got := resp.Header.Get("Location"); got != want {
			t.Errorf("back=%q: переход на %q", back, got)
		}
	}
}

func TestViewPasswordSettings(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	form := func(p string) url.Values { return url.Values{"view_password": {p}, "view_password2": {p}} }
	resp, body := e.post(t, "/admin/settings/view-password", form(viewPass))
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "To protect viewing, set the admin password first.")

	adm := e.lock(t)
	viewer := e.signIn(t, viewPass)
	const different = "The viewing password and the admin password must be different"
	for _, tt := range []struct {
		name, path string
		form       url.Values
		want       string
	}{
		{"короткий", "view-password", form("short"), "Must be at least 8 characters"},
		{"как у админки", "view-password", form(adminPass), different},
		{"админский как на просмотр", "password", url.Values{"password": {viewPass}, "password2": {viewPass}}, different},
		{"убрать админский", "password", url.Values{"action": {"remove"}}, "To remove this password, remove the viewing password first."},
	} {
		resp, body = e.post(t, "/admin/settings/"+tt.path, tt.form, "Cookie", adm)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, tt.want) {
			t.Errorf("%s: код %d", tt.name, resp.StatusCode)
		}
		if strings.Contains(body, adminPass) || strings.Contains(body, viewPass) {
			t.Errorf("%s: пароль вернулся в страницу", tt.name)
		}
	}

	// Saving other settings keeps both passwords, also after a restart.
	resp, body = e.post(t, "/admin/settings", url.Values{"title": {"Дом"}, "theme": {"dark"}, "interval": {"60"}, "domain_days": {"30"},
		"raw": {"10"}, "hourly": {"365"}, "incidents": {"365"}}, "Cookie", adm)
	wantStatus(t, resp, body, http.StatusSeeOther)
	saved, err := config.NewHolder(context.Background(), e.st)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []config.Settings{e.cfg.Get().Settings, saved.Get().Settings} {
		if s.Title != "Дом" || s.PasswordHash == "" || s.ViewPasswordHash == "" {
			t.Errorf("настройки: %+v", s)
		}
	}
	if _, body = get(t, e.srv.URL+"/admin/export", map[string]string{"Cookie": adm}); strings.Contains(body, "pbkdf2") {
		t.Error("пароль попал в экспорт")
	}

	// A new viewing password closes the logins for viewing but not the admin ones.
	resp, body = e.post(t, "/admin/settings/view-password", form(viewPass+"-2"), "Cookie", adm)
	wantStatus(t, resp, body, http.StatusSeeOther)
	resp, body = get(t, e.srv.URL+"/", map[string]string{"Cookie": viewer})
	wantStatus(t, resp, body, http.StatusSeeOther)
	resp, body = get(t, e.srv.URL+"/admin/settings", map[string]string{"Cookie": adm})
	wantStatus(t, resp, body, http.StatusOK)

	// Without the password viewing is open again.
	resp, body = e.post(t, "/admin/settings/view-password", url.Values{"action": {"remove"}}, "Cookie", adm)
	wantStatus(t, resp, body, http.StatusSeeOther)
	resp, body = get(t, e.srv.URL+"/", nil)
	wantStatus(t, resp, body, http.StatusOK)
}

// An open page finds out at once that it needs a login, and gets nothing after that.
func TestEventsViewPassword(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	open := func(cookie string) <-chan sseEvent {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/events", nil)
		req.Header.Set("Cookie", cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return readEvents(resp)
	}
	onlyReload := func(c <-chan sseEvent) {
		t.Helper()
		var names []string
		for ev := range c {
			names = append(names, ev.name)
		}
		if ctx.Err() != nil || len(names) != 1 || names[0] != "reload" {
			t.Errorf("события %v, %v", names, ctx.Err())
		}
	}
	before := open("")
	waitEvent(t, before, "banners", "")
	adm := e.lock(t)
	for ev := range before { // the reload after the admin password may come first
		if ev.name != "reload" && ev.name != "attention" && ev.name != "summary" && ev.name != "banners" {
			t.Errorf("событие %s", ev.name)
		}
	}
	onlyReload(open(""))

	viewer := open(e.signIn(t, viewPass))
	waitEvent(t, viewer, "banners", "")
	resp, body := e.post(t, "/admin/settings/view-password", url.Values{"view_password": {viewPass + "2"}, "view_password2": {viewPass + "2"}}, "Cookie", adm)
	wantStatus(t, resp, body, http.StatusSeeOther)
	onlyReload(viewer)
}
