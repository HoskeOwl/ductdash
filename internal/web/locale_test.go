package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/store"
	"github.com/HoskeOwl/ductdash/internal/yamlio"
)

func (e *env) setLanguage(t *testing.T, code string) {
	t.Helper()
	if _, err := e.cfg.Update(context.Background(), func(s *config.Snapshot) error {
		s.Settings.Language = code
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Priority: the setting, then the default language from the environment, then English.
func TestLanguagePriority(t *testing.T) {
	tests := []struct {
		name, def, set, lang, want string
	}{
		{"ничего не задано", "", "", "en", "Homepage</a>"},
		{"из окружения", "ru", "", "ru", "Главная</a>"},
		{"настройка важнее окружения", "ru", "es", "es", "Inicio</a>"},
		{"английский в настройках важнее окружения", "ru", "en", "en", "Homepage</a>"},
		{"языка из настроек больше нет", "ru", "xx", "ru", "Главная</a>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := i18n.Builtin()
			if tt.def != "" {
				if err := c.SetDefault(tt.def); err != nil {
					t.Fatal(err)
				}
			}
			e := newEnv(t, "", "", func(o *Options) { o.Locales = c })
			e.setLanguage(t, tt.set)
			resp, body := get(t, e.srv.URL+"/", nil)
			wantText(t, body, `<html lang="`+tt.lang+`" dir="ltr"`, tt.want)
			if got := resp.Header.Get("Content-Language"); got != tt.lang {
				t.Errorf("Content-Language = %q", got)
			}
		})
	}
}

// The language from the form is visible on all pages at once, and an unknown one is not saved.
func TestLanguageForm(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	form := func(lang string) url.Values {
		return url.Values{"title": {""}, "timezone": {""}, "theme": {"auto"}, "language": {lang}, "interval": {"60"},
			"domain_days": {"30"}, "raw": {"90"}, "hourly": {"365"}, "incidents": {"365"}}
	}
	_, body := get(t, e.srv.URL+"/admin/settings", nil)
	wantText(t, body, `<option value="" selected>Server default (English)</option>`, `<option value="ar" lang="ar">العربية</option>`)

	resp, body := e.post(t, "/admin/settings", form("ru"))
	wantStatus(t, resp, body, http.StatusSeeOther)
	_, body = get(t, e.srv.URL+"/admin/settings?done=saved", nil)
	wantText(t, body, "Настройки сохранены.", `<option value="ru" lang="ru" selected>Русский</option>`)
	_, body = get(t, e.srv.URL+"/status", nil)
	wantText(t, body, `<html lang="ru"`, "13 проб: ")

	resp, body = e.post(t, "/admin/settings", form("xx"))
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Этот язык недоступен. Выберите другой", "Не сохранено: исправьте 1 поле.")
	if got := e.cfg.Get().Settings.Language; got != "ru" {
		t.Errorf("язык = %q", got)
	}

	// The language, like the theme, is not a portable setting: an import does not reset it.
	next := yamlio.Merge(e.cfg.Get(), yamlio.ToSnapshot(yamlio.FromSnapshot(e.cfg.Get())), yamlio.ModeReplace)
	if next.Settings.Language != "ru" {
		t.Errorf("после импорта язык = %q", next.Settings.Language)
	}
}

var leftoverRe = regexp.MustCompile(`>[^<]*\{[a-z]+\}[^<]*<`)

// All pages open in all languages and show no unfilled placeholders.
func TestPagesInEveryLanguage(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	mockupStates(t, e)
	e.addAlerts(t)
	s := e.cfg.Get()
	paths := []string{"/", "/status", "/nothing", "/probes/" + itoa(s.Probes[0].ID), "/admin", "/admin/cards", "/admin/cards/new",
		"/admin/probes", "/admin/probes/new", "/admin/probes/" + itoa(s.Probes[0].ID), "/admin/notify/channels", "/admin/notify/channels/new",
		"/admin/notify/groups/" + itoa(s.Groups[0].ID), "/admin/import", "/admin/settings", "/admin/login"}
	for _, o := range i18n.Builtin().Options() {
		e.setLanguage(t, o.Code)
		dir := "ltr"
		if o.Code == "ar" {
			dir = "rtl"
		}
		for _, view := range []string{"desktop", "mobile"} {
			for _, p := range paths {
				resp, body := get(t, e.srv.URL+p, map[string]string{"Cookie": "hw_view=" + view})
				if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound && p != "/admin/login" {
					t.Errorf("%s %s %s: код %d", o.Code, view, p, resp.StatusCode)
				}
				if resp.StatusCode == http.StatusOK && !strings.Contains(body, `<html lang="`+o.Code+`" dir="`+dir+`"`) {
					t.Errorf("%s %s %s: нет языка или направления в html", o.Code, view, p)
				}
				if m := leftoverRe.FindString(body); m != "" {
					t.Errorf("%s %s %s: %s", o.Code, view, p, m)
				}
			}
		}
	}
}

type failingProber struct{}

func (failingProber) Check(context.Context) probe.Result {
	return probe.Result{Code: "502", Err: "code 502 is not a success code"}
}

// A failure cause is stored in English and shown in the site language.
func TestCauseTranslated(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "", func(o *Options) {
		o.Admin.NewProber = func(config.Probe) (probe.Prober, error) { return failingProber{}, nil }
	})
	e.setLanguage(t, "ru")
	resp, body := e.post(t, "/admin/probes/"+itoa(e.probeID(t, "Jellyfin"))+"/check", url.Values{}, "HX-Request", "true")
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "Код 502 не входит в коды успеха. Состояние сменится на «Не работает» после")
}

// A custom file in the data directory adds a language without changing the site. What it lacks is shown in English.
func TestCustomLanguage(t *testing.T) {
	dir := t.TempDir()
	months := `["1","2","3","4","5","6","7","8","9","10","11","12"]`
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("eo.json", `{"name":"Esperanto","months":`+months+`,"months_short":`+months+`,"weekdays":["a","b","c","d","e","f","g"],
		"messages":{"Monitoring":"Monitorado"}}`)
	write("bad.json", `{"name":`)
	e := newEnv(t, "testdata/status.yaml", "", func(o *Options) {
		o.Locales = i18n.Load(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	})
	_, body := get(t, e.srv.URL+"/admin/settings", nil)
	wantText(t, body, `<option value="eo" lang="eo">Esperanto</option>`)
	if strings.Contains(body, `value="bad"`) {
		t.Error("файл с ошибкой попал в список")
	}
	e.setLanguage(t, "eo")
	_, body = get(t, e.srv.URL+"/status", nil)
	wantText(t, body, `<html lang="eo"`, "Monitorado", "Homepage")
}

// An open event stream switches to the new language without reconnecting.
func TestEventsFollowLanguage(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	c := readEvents(resp)
	id := itoa(e.probeID(t, "Jellyfin"))
	e.feed(t, "Jellyfin", "o")
	waitEvent(t, c, "probe-"+id, "Up")
	e.setLanguage(t, "ru")
	e.feed(t, "Jellyfin", "o")
	waitEvent(t, c, "probe-"+id, "Работает")
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// countingStore counts how many times the settings are read from the database.
type countingStore struct {
	*store.Store
	loads atomic.Int32
}

func (c *countingStore) LoadSnapshot(ctx context.Context) (*config.Snapshot, error) {
	c.loads.Add(1)
	return c.Store.LoadSnapshot(ctx)
}

// The settings are kept in memory: pages do not read them from the database, and a change is visible at once.
func TestSettingsCached(t *testing.T) {
	var cs *countingStore
	e := newEnv(t, "testdata/mockup.yaml", "", func(o *Options) {
		cs = &countingStore{Store: o.Stats.(*store.Store)}
		cfg, err := config.NewHolder(context.Background(), cs)
		if err != nil {
			t.Fatal(err)
		}
		o.Config = cfg
	})
	start := cs.loads.Load()
	paths := []string{"/", "/status", "/admin", "/admin/cards", "/admin/probes", "/admin/notify/channels", "/admin/import", "/admin/settings"}
	for range 3 {
		for _, p := range paths {
			resp, body := get(t, e.srv.URL+p, nil)
			wantStatus(t, resp, body, http.StatusOK)
		}
	}
	if n := cs.loads.Load() - start; n != 0 {
		t.Errorf("страницы прочитали настройки из базы %d раз", n)
	}
	resp, body := e.post(t, "/admin/sections", url.Values{"name": {"Новый раздел"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	_, body = get(t, e.srv.URL+"/admin/cards", nil)
	wantText(t, body, "Новый раздел")
}
