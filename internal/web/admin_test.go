package web

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// testToken looks like a real bot token but opens nothing.
const testToken = "123456789:AAEtestTESTtestTESTtestTESTtestTEST"

type sentMessages struct {
	urls []string
	err  error
}

func (s *sentMessages) Send(_ context.Context, u string, _ notify.Message) error {
	s.urls = append(s.urls, u)
	return s.err
}

type fakeChats struct {
	token string
	list  notify.ChatList
}

func (f *fakeChats) Start(_ context.Context, token string) (notify.ChatList, error) {
	f.token = token
	return notify.ChatList{ID: "s1", Bot: "test_bot", Version: 1}, nil
}

func (f *fakeChats) Poll(_ context.Context, id string) (notify.ChatList, bool) {
	return f.list, id == "s1"
}

type fixedProber struct{}

func (fixedProber) Check(context.Context) probe.Result {
	return probe.Result{OK: true, Code: "200", Latency: 38 * time.Millisecond}
}

// post submits a form the way a browser without JavaScript does. hdr adds and replaces headers.
func (e *env) post(t *testing.T, path string, v url.Values, hdr ...string) (*http.Response, string) {
	t.Helper()
	return e.send(t, path, "application/x-www-form-urlencoded", strings.NewReader(v.Encode()), hdr...)
}

func (e *env) send(t *testing.T, path, ct string, body io.Reader, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, body)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Origin", e.srv.URL)
	for i := 0; i < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// upload submits a multipart form with a file.
func (e *env) upload(t *testing.T, path string, v url.Values, name string, data []byte) (*http.Response, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, vs := range v {
		for _, x := range vs {
			_ = w.WriteField(k, x)
		}
	}
	if name != "" {
		p, _ := w.CreateFormFile("file", name)
		_, _ = p.Write(data)
	}
	_ = w.Close()
	return e.send(t, path, w.FormDataContentType(), &buf)
}

func wantStatus(t *testing.T, resp *http.Response, body string, want int) {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("%s: код %d, нужен %d\n%s", resp.Request.URL.Path, resp.StatusCode, want, body)
	}
}

func wantText(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("нет %q", w)
		}
	}
}

// addAlerts adds two channels and two groups.
func (e *env) addAlerts(t *testing.T) {
	t.Helper()
	if _, err := e.cfg.Update(context.Background(), func(s *config.Snapshot) error {
		s.Channels = []config.Channel{{Name: "Семья", Type: "telegram", URL: "telegram://" + testToken + "@telegram?chats=111"},
			{Name: "Окружение", Type: "telegram", URL: "env:DUCTDASH_TG_URL"}}
		s.Groups = []config.Group{{Name: "Дом", Channels: []string{"Семья"}, Events: slices.Clone(config.Events)},
			{Name: "Срочно", Channels: []string{"Семья", "Окружение"}, Events: []string{"down"}}}
		for i := range s.Probes {
			s.Probes[i].Notify = []string{"Дом"}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAdminPages(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	e.addAlerts(t)
	s := e.cfg.Get()
	pages := []string{"/admin", "/admin/cards", "/admin/cards/new", "/admin/probes", "/admin/probes/new",
		fmt.Sprintf("/admin/probes/%d", s.Probes[0].ID), fmt.Sprintf("/admin/probes/%d/delete", s.Probes[0].ID),
		"/admin/notify/channels", "/admin/notify/channels/new", fmt.Sprintf("/admin/notify/channels/%d", s.Channels[0].ID),
		fmt.Sprintf("/admin/notify/channels/%d/delete", s.Channels[0].ID), "/admin/notify/groups", "/admin/notify/groups/new",
		fmt.Sprintf("/admin/notify/groups/%d", s.Groups[1].ID), "/admin/import", "/admin/settings", "/admin/export"}
	for _, view := range []string{"desktop", "mobile"} {
		for _, p := range pages {
			resp, body := get(t, e.srv.URL+p, map[string]string{"Cookie": "hw_view=" + view})
			wantStatus(t, resp, body, http.StatusOK)
			if strings.Contains(body, testToken) {
				t.Errorf("%s (%s): в ответе токен канала", p, view)
			}
		}
	}
	for _, p := range []string{"/admin/cards/999", "/admin/probes/999", "/admin/notify/groups/999", "/admin/notify/channels/x", "/admin/nope"} {
		if resp, body := get(t, e.srv.URL+p, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
}

func TestAdminOrigin(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	tests := []struct {
		name string
		hdr  []string
		want int
	}{
		{"свой Origin", nil, http.StatusSeeOther},
		{"чужой Origin", []string{"Origin", "http://evil.example"}, http.StatusForbidden},
		{"без Origin", []string{"Origin", ""}, http.StatusForbidden},
		{"Origin null", []string{"Origin", "null"}, http.StatusForbidden},
		{"Sec-Fetch-Site: cross-site", []string{"Sec-Fetch-Site", "cross-site"}, http.StatusForbidden},
		{"Sec-Fetch-Site: same-origin за прокси", []string{"Sec-Fetch-Site", "same-origin", "Origin", "https://home.example"}, http.StatusSeeOther},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := e.post(t, "/admin/sections", url.Values{"name": {"Раздел " + strconv.Itoa(i)}}, tt.hdr...)
			wantStatus(t, resp, body, tt.want)
		})
	}
}

func TestAdminPassword(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	resp, body := e.post(t, "/admin/settings/password", url.Values{"password": {"короче"}, "password2": {"короче"}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	resp, body = e.post(t, "/admin/settings/password", url.Values{"password": {"test-password"}, "password2": {"test-passwor"}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "The passwords do not match")
	if strings.Contains(body, "test-passwor") {
		t.Error("пароль вернулся в страницу")
	}
	resp, body = e.post(t, "/admin/settings/password", url.Values{"password": {"test-password"}, "password2": {"test-password"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	cookie := resp.Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite == 0 {
		t.Errorf("cookie без защиты: %+v", cookie)
	}

	for _, p := range []string{"/admin", "/admin/export", "/admin/backup", "/admin/notify/chats/s1"} {
		resp, body = get(t, e.srv.URL+p, nil)
		wantStatus(t, resp, body, http.StatusSeeOther)
		if !strings.HasPrefix(resp.Header.Get("Location"), "/admin/login") {
			t.Errorf("%s ведёт на %s", p, resp.Header.Get("Location"))
		}
	}
	resp, body = e.post(t, "/admin/sections", url.Values{"name": {"Без входа"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	if slices.ContainsFunc(e.cfg.Get().Sections, func(s config.Section) bool { return s.Name == "Без входа" }) {
		t.Error("запись прошла без входа")
	}
	resp, body = get(t, e.srv.URL+"/", nil)
	wantStatus(t, resp, body, http.StatusOK) // the home page is open without a password

	resp, body = e.post(t, "/admin/login", url.Values{"password": {"nope"}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Wrong password. Try again.")
	tests := []struct{ back, want string }{{"/admin/cards", "/admin/cards"}, {"//evil.example", "/admin"}, {"https://evil.example/admin", "/admin"}}
	for _, tt := range tests {
		resp, body = e.post(t, "/admin/login", url.Values{"password": {"test-password"}, "back": {tt.back}})
		wantStatus(t, resp, body, http.StatusSeeOther)
		if got := resp.Header.Get("Location"); got != tt.want {
			t.Errorf("back=%s: переход на %s", tt.back, got)
		}
	}
	in := "hw_session=" + resp.Cookies()[0].Value
	resp, body = get(t, e.srv.URL+"/admin", map[string]string{"Cookie": in})
	wantStatus(t, resp, body, http.StatusOK)

	// Changing the password closes other logins.
	resp, body = e.post(t, "/admin/settings/password", url.Values{"password": {"test-password-2"}, "password2": {"test-password-2"}},
		"Cookie", "hw_session="+cookie.Value)
	wantStatus(t, resp, body, http.StatusSeeOther)
	resp, body = get(t, e.srv.URL+"/admin", map[string]string{"Cookie": in})
	wantStatus(t, resp, body, http.StatusSeeOther)
}

// TestProbeForm: errors next to fields, the input is not lost, the saved changes are visible without a restart.
func TestProbeForm(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	p := e.cfg.Get().Probes[0]
	path := fmt.Sprintf("/admin/probes/%d", p.ID)
	form := url.Values{"type": {"http"}, "name": {""}, "target": {"cloud.example.com"}, "interval": {"60"}, "timeout": {"5"}, "fail": {"3"},
		"codes": {"200-1999"}, "degraded": {"1234"}, "body": {`"installed":true`}, "method": {"GET"}}
	resp, body := e.post(t, path, form)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Not saved: fix 3 fields.", "Name, address, success codes.", "Enter a name", "Add http:// or https:// at the beginning",
		"Codes range from 100 to 599. Fix 1999", `value="cloud.example.com"`, `value="200-1999"`, `value="1234"`, `&#34;installed&#34;:true`, `aria-invalid="true"`)
	if e.cfg.Get().Probes[0].Name != p.Name {
		t.Error("форма с ошибкой сохранилась")
	}

	form.Set("name", "Облако")
	form.Set("target", "https://cloud.example.com")
	form.Set("codes", "200-209,301")
	resp, body = e.post(t, path, form)
	wantStatus(t, resp, body, http.StatusSeeOther)
	_, body = get(t, e.srv.URL+"/status", nil)
	wantText(t, body, "Облако")
	if strings.Contains(body, ">"+p.Name+"<") {
		t.Error("мониторинг показывает старое название")
	}

	// A trial check works with the values from the form and saves nothing.
	form.Set("name", "Не сохранять")
	resp, body = e.post(t, path+"/check", form)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "Code 200, 38 ms", `value="Не сохранять"`)
	if e.cfg.Get().Probes[0].Name != "Облако" {
		t.Error("пробная проверка сохранила форму")
	}

	// Changing the type without JavaScript: gRPC fields appear and the input stays.
	form.Set("type", "grpc")
	resp, body = e.post(t, "/admin/probes/form", form)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "UNIMPLEMENTED", `value="Не сохранять"`, "Connect over TLS")

	n, cards := len(e.cfg.Get().Probes), e.cfg.Get().CardCount()
	for _, op := range []struct {
		path   string
		paused bool
	}{{"/pause", true}, {"/resume", false}} {
		resp, body = e.post(t, path+op.path, nil)
		wantStatus(t, resp, body, http.StatusSeeOther)
		if e.cfg.Get().Probes[0].Paused != op.paused {
			t.Errorf("%s не сработал", op.path)
		}
	}
	resp, body = e.post(t, path+"/delete", nil)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if s := e.cfg.Get(); len(s.Probes) != n-1 || s.CardCount() != cards {
		t.Errorf("после удаления пробы: проб %d, карточек %d", len(s.Probes), s.CardCount())
	}
}

func cardOf(t *testing.T, e *env, name string) config.Card {
	t.Helper()
	for _, s := range e.cfg.Get().Sections {
		for _, c := range s.Cards {
			if c.Name == name {
				return c
			}
		}
	}
	t.Fatalf("нет карточки %s", name)
	return config.Card{}
}

// TestCardColor: a color from the palette, a custom color from the text field and an error in the notation.
func TestCardColor(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	c := cardOf(t, e, "Nextcloud")
	path := fmt.Sprintf("/admin/cards/%d", c.ID)
	section := fmt.Sprint(e.cfg.Get().Sections[0].ID)
	tests := []struct{ name, color, css, want string }{
		{"палитра важнее текста", "#a1dbff", "#123456", "#a1dbff"},
		{"текст", "custom", "#7B5CFF", "#7b5cff"},
		{"короткая запись", "custom", " #F0a ", "#ff00aa"},
		{"готовое значение от скрипта", "#102030", "tomato", "#102030"},
		{"не цвет", "custom", "nope<", ""},
		{"пусто", "custom", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := cardOf(t, e, "Nextcloud").Color
			form := url.Values{"name": {"Nextcloud"}, "section": {section}, "url": {"https://example.com/x"}, "icon": {"builtin:folder"},
				"color": {tt.color}, "color_css": {tt.css}}
			resp, body := e.upload(t, path, form, "", nil)
			if tt.want == "" {
				wantStatus(t, resp, body, http.StatusUnprocessableEntity)
				wantText(t, body, "Enter a color like #7b5cff", `value="`+html.EscapeString(tt.css)+`"`, "data-color-custom checked")
				if got := cardOf(t, e, "Nextcloud").Color; got != before {
					t.Errorf("сохранён цвет %q", got)
				}
				return
			}
			wantStatus(t, resp, body, http.StatusSeeOther)
			if got := cardOf(t, e, "Nextcloud").Color; got != tt.want {
				t.Errorf("цвет %q, ожидался %q", got, tt.want)
			}
			_, body = get(t, e.srv.URL+path, nil)
			wantText(t, body, `name="color_css" type="text" value="`+tt.want+`"`)
		})
	}
}

func files(t *testing.T, d icons.Dir) []string {
	t.Helper()
	f, err := d.Files()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// TestCardOwnIcon checks that a custom icon is deleted from disk when it is replaced, switched back to a built-in one or the card is deleted.
func TestCardOwnIcon(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	s := e.cfg.Get()
	form := func(icon string) url.Values {
		return url.Values{"name": {"Облако"}, "section": {fmt.Sprint(s.Sections[0].ID)}, "url": {"https://example.com/x"}, "icon": {icon}, "color": {"#a1dbff"}}
	}
	id := cardOf(t, e, "Nextcloud").ID
	path := fmt.Sprintf("/admin/cards/%d", id)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><script>alert(1)</script><path onclick="x()" d="M0 0h24"/></svg>`)

	bad := []struct {
		name, file string
		data       []byte
		want       string
	}{
		{"чужое расширение", "evil.html", []byte("<html>"), "PNG, SVG, WebP, and ICO"},
		{"больше 512 КБ", "big.svg", bytes.Repeat([]byte("a"), 512<<10+1), "512 KB"},
		{"не картинка", "x.png", []byte("not png"), ""},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := e.upload(t, path, form("builtin:folder"), tt.file, tt.data)
			wantStatus(t, resp, body, http.StatusUnprocessableEntity)
			wantText(t, body, tt.want, `value="Облако"`)
			if f := files(t, e.icons); len(f) != 0 {
				t.Errorf("остались файлы %v", f)
			}
		})
	}

	resp, body := e.upload(t, path, form("builtin:folder"), "../../etc/my cloud.svg", svg)
	wantStatus(t, resp, body, http.StatusSeeOther)
	own := fmt.Sprintf("card-%d.svg", id)
	if f := files(t, e.icons); !slices.Equal(f, []string{own}) || cardOf(t, e, "Облако").Icon != own {
		t.Fatalf("файлы %v, иконка %s", f, cardOf(t, e, "Облако").Icon)
	}
	resp, body = get(t, e.srv.URL+"/icons/"+own, nil)
	wantStatus(t, resp, body, http.StatusOK)
	if strings.Contains(body, "script") || strings.Contains(body, "onclick") || resp.Header.Get("Content-Security-Policy") == "" {
		t.Errorf("SVG не очищен или без CSP: %s", body)
	}

	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89" +
		"\x00\x00\x00\rIDATx\x9cc\xf8\xcf\xc0\xf0\x1f\x00\x05\x00\x01\xff\x89\x99=\x1d\x00\x00\x00\x00IEND\xaeB`\x82")
	resp, body = e.upload(t, path, form(own), "n.png", png)
	wantStatus(t, resp, body, http.StatusSeeOther)
	own = fmt.Sprintf("card-%d.png", id)
	if f := files(t, e.icons); !slices.Equal(f, []string{own}) {
		t.Errorf("после замены: %v", f)
	}
	resp, body = e.upload(t, path, form("builtin:folder"), "", nil)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if f := files(t, e.icons); len(f) != 0 {
		t.Errorf("после возврата к встроенной: %v", f)
	}
	e.upload(t, path, form("builtin:folder"), "n.png", png)
	probes := len(e.cfg.Get().Probes)
	resp, body = e.post(t, path+"/delete", nil)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if f := files(t, e.icons); len(f) != 0 || len(e.cfg.Get().Probes) != probes {
		t.Errorf("после удаления карточки: файлы %v", f)
	}

	// A new card with another card's icon name does not get the file of that card.
	v := form("../ductdash.db")
	resp, body = e.upload(t, "/admin/cards", v, "", nil)
	if resp.StatusCode == http.StatusSeeOther && strings.Contains(cardOf(t, e, "Облако").Icon, "..") {
		t.Error("имя иконки от пользователя попало в настройки")
	}
}

func TestReorder(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	s := e.cfg.Get()
	ids := func(sec int) []int64 {
		var out []int64
		for _, c := range e.cfg.Get().Sections[sec].Cards {
			out = append(out, c.ID)
		}
		return out
	}
	a, b := ids(0), ids(1)
	resp, body := e.post(t, "/admin/cards/reorder", url.Values{"order": {""}, "move": {fmt.Sprintf("card-%d-down", a[0])}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	if got := ids(0); got[0] != a[1] || got[1] != a[0] {
		t.Errorf("порядок %v", got)
	}
	resp, body = e.post(t, "/admin/cards/reorder", url.Values{"move": {fmt.Sprintf("section-%d-down", s.Sections[0].ID)}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	if e.cfg.Get().Sections[0].ID != s.Sections[1].ID {
		t.Error("раздел не сдвинулся")
	}
	// An order with a missing card is not applied.
	before := fmt.Sprint(ids(0), ids(1))
	e.post(t, "/admin/cards/reorder", url.Values{"order": {fmt.Sprintf("%d:%d;%d:%d", s.Sections[0].ID, a[0], s.Sections[1].ID, b[0])}})
	if got := fmt.Sprint(ids(0), ids(1)); got != before {
		t.Errorf("неполный порядок применён: %s", got)
	}
}

// TestProbeBlocks checks that blocks are created, renamed, reordered and deleted, while the probes stay.
func TestProbeBlocks(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	total := len(e.cfg.Get().Probes)
	layout := func() string {
		var out []string
		for _, b := range e.cfg.Get().ProbesByBlock() {
			var names []string
			for _, p := range b.Probes {
				names = append(names, p.Name)
			}
			if b.ID == 0 && len(names) > 3 {
				names = append(names[:3:3], "…")
			}
			out = append(out, b.Name+"["+strings.Join(names, " ")+"]")
		}
		return strings.Join(out, " ")
	}
	want := func(s string) {
		t.Helper()
		if got := layout(); got != s {
			t.Errorf("получено %s, ожидалось %s", got, s)
		}
		if n := len(e.cfg.Get().Probes); n != total {
			t.Errorf("проб стало %d из %d", n, total)
		}
	}
	ok := func(path string, v url.Values) {
		t.Helper()
		resp, body := e.post(t, path, v)
		wantStatus(t, resp, body, http.StatusSeeOther)
	}
	probeForm := func(name string) url.Values {
		return url.Values{"type": {"http"}, "name": {name}, "target": {"https://example.com"}, "timeout": {"5"}, "method": {"GET"}, "code": {"200-299"}}
	}
	id := func(name string) string { return fmt.Sprint(e.probeID(t, name)) }

	ok("/admin/blocks", url.Values{"name": {"Data"}})
	resp, body := e.post(t, "/admin/blocks", url.Values{"name": {"Data"}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "A block with this name already exists")

	// From the probe form: a new block, then an existing one.
	v := probeForm("Nextcloud")
	v["block"] = []string{"new"}
	resp, body = e.post(t, "/admin/probes/"+id("Nextcloud"), v)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Enter a block name", `<option value="new" selected>`)
	v["new_block"] = []string{"Net"}
	ok("/admin/probes/"+id("Nextcloud"), v)
	want("Data[] Net[Nextcloud] [Vaultwarden Audiobookshelf Gitea …]")
	net := fmt.Sprint(e.cfg.Get().Blocks[1].ID)
	v = probeForm("Vaultwarden")
	v["block"] = []string{net}
	ok("/admin/probes/"+id("Vaultwarden"), v)
	want("Data[] Net[Nextcloud Vaultwarden] [Audiobookshelf Gitea Paperless …]")
	_, body = get(t, e.srv.URL+"/admin/probes/"+id("Vaultwarden"), nil)
	wantText(t, body, `<option value="`+net+`" selected>Net</option>`)
	// Saving without the block field does not reset it, a trial check does not depend on the block.
	ok("/admin/probes/"+id("Vaultwarden"), probeForm("Vaultwarden"))
	resp, body = e.post(t, "/admin/probes/"+id("Vaultwarden")+"/check", v)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "Code 200")

	// Arrows: a probe swaps places with its neighbor in the block, the outermost one stays in place.
	ok("/admin/probes/reorder", url.Values{"move": {"probe-" + id("Vaultwarden") + "-up"}})
	ok("/admin/probes/reorder", url.Values{"move": {"probe-" + id("Vaultwarden") + "-up"}})
	ok("/admin/probes/reorder", url.Values{"move": {"probe-" + id("Gitea") + "-up"}})
	ok("/admin/probes/reorder", url.Values{"move": {"block-" + net + "-up"}})
	want("Net[Vaultwarden Nextcloud] Data[] [Gitea Audiobookshelf Paperless …]")

	// Dragging sends the whole order.
	data := fmt.Sprint(e.cfg.Get().Blocks[1].ID)
	var rest []string
	for _, p := range e.cfg.Get().Probes {
		if p.Block == "" && p.Name != "Gitea" {
			rest = append(rest, fmt.Sprint(p.ID))
		}
	}
	order := net + ":" + id("Nextcloud") + ";" + data + ":" + id("Gitea") + "," + id("Vaultwarden") + ";0:" + strings.Join(rest, ",")
	ok("/admin/probes/reorder", url.Values{"order": {order}})
	moved := "Net[Nextcloud] Data[Gitea Vaultwarden] [Audiobookshelf Paperless Home Assistant …]"
	want(moved)
	for _, tt := range []struct {
		name, order string
		status      int
	}{
		{"потеряна проба", net + ":;" + data + ":;0:" + strings.Join(rest, ","), http.StatusUnprocessableEntity},
		{"потерян блок", net + ":" + id("Nextcloud") + ";0:" + strings.Join(rest, ","), http.StatusUnprocessableEntity},
		{"проба дважды", order + "," + rest[0], http.StatusUnprocessableEntity},
		{"мусор", "x:1", http.StatusBadRequest},
	} {
		resp, body = e.post(t, "/admin/probes/reorder", url.Values{"order": {tt.order}})
		if resp.StatusCode != tt.status {
			t.Errorf("%s: код %d", tt.name, resp.StatusCode)
		}
	}
	want(moved)

	for _, view := range []string{"desktop", "mobile"} {
		_, body = get(t, e.srv.URL+"/status", map[string]string{"Cookie": "hw_view=" + view})
		pos := -1
		for _, s := range []string{">Net</h2>", ">Nextcloud</a>", ">Data</h2>", ">Gitea</a>", ">Vaultwarden</a>", ">Other probes</h2>", ">Audiobookshelf</a>"} {
			i := strings.Index(body, s)
			if i <= pos {
				t.Errorf("%s: %s стоит не на своём месте", view, s)
			}
			pos = i
		}
		for _, p := range []string{"/admin/probes", "/admin/probes?rename=" + net, "/admin/probes/new", "/admin/blocks/" + net + "/delete"} {
			resp, body = get(t, e.srv.URL+p, map[string]string{"Cookie": "hw_view=" + view})
			wantStatus(t, resp, body, http.StatusOK)
			wantText(t, body, "Net")
		}
	}

	ok("/admin/blocks/"+net, url.Values{"name": {"Network"}})
	want(strings.Replace(moved, "Net[", "Network[", 1))
	resp, body = e.post(t, "/admin/blocks/"+net, url.Values{"name": {"Data"}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	want(strings.Replace(moved, "Net[", "Network[", 1))
	ok("/admin/blocks/"+data+"/delete", nil)
	if s := e.cfg.Get(); len(s.Blocks) != 1 || len(s.Probes) != total || len(s.ProbesByBlock()[1].Probes) != total-1 {
		t.Errorf("после удаления блока: %s", layout())
	}
}

func TestChannelForm(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	e.addAlerts(t)
	resp, body := e.post(t, "/admin/notify/channels", url.Values{"mode": {"telegram"}, "name": {""}, "token": {testToken}, "chats": {"-100777, 5"}})
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	if strings.Contains(body, testToken) {
		t.Fatal("токен попал в страницу с ошибкой")
	}
	// The token stayed on the server: there is no need to enter it again.
	_, rest, _ := strings.Cut(body, `name="token_ref" value="`)
	ref, _, _ := strings.Cut(rest, `"`)
	resp, body = e.post(t, "/admin/notify/channels", url.Values{"mode": {"telegram"}, "name": {"Новый"}, "token": {""}, "token_ref": {ref}, "chats": {"-100777, 5"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	s := e.cfg.Get()
	i := slices.IndexFunc(s.Channels, func(c config.Channel) bool { return c.Name == "Новый" })
	if tg, ok := config.ParseTelegramURL(s.Channels[i].URL); !ok || tg.Token != testToken || !slices.Equal(tg.Chats, []string{"-100777", "5"}) {
		t.Errorf("канал сохранён неверно: %v", ok)
	}

	// An empty token keeps the previous one, the new name reaches the groups.
	path := fmt.Sprintf("/admin/notify/channels/%d", s.Channels[0].ID)
	resp, body = e.post(t, path, url.Values{"mode": {"telegram"}, "name": {"Родные"}, "chats": {"222"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	s = e.cfg.Get()
	if tg, _ := config.ParseTelegramURL(s.Channels[0].URL); tg.Token != testToken || tg.Chats[0] != "222" {
		t.Error("прежний токен потерян")
	}
	if !slices.Equal(s.Groups[1].Channels, []string{"Родные", "Окружение"}) {
		t.Errorf("каналы группы: %v", s.Groups[1].Channels)
	}

	resp, body = e.post(t, path+"/test", nil)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "Test sent.")
	e.sent.err = errors.New("чат не найден")
	_, body = e.post(t, path+"/test", nil)
	wantText(t, body, "Test not sent.", "чат не найден")

	resp, body = e.post(t, path+"/delete", nil)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if s = e.cfg.Get(); !slices.Equal(s.Groups[1].Channels, []string{"Окружение"}) {
		t.Errorf("после удаления канала: %v", s.Groups[1].Channels)
	}
}

func TestWebhookChannelForm(t *testing.T) {
	const discordKey, slackKey = "Example-Discord_Secret", "ExampleSlackSecret0123456789"
	tests := []struct{ mode, hook, secret, saved, address, wrong, hint string }{
		{"discord", "https://discord.com/api/webhooks/123456/" + discordKey, discordKey, "discord://" + discordKey + "@123456",
			"discord://••••••", "https://example.com/" + discordKey, "A Discord webhook looks like"},
		{"slack", "https://hooks.slack.com/services/T00000000/B00000000/" + slackKey, slackKey, "slack://hook:T00000000-B00000000-" + slackKey + "@webhook",
			"slack://••••••", "https://example.com/" + slackKey, "A Slack webhook looks like"},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			e := newEnv(t, "testdata/status.yaml", "")
			e.addAlerts(t)
			const path = "/admin/notify/channels"
			find := func(name string) config.Channel {
				t.Helper()
				s := e.cfg.Get()
				i := slices.IndexFunc(s.Channels, func(c config.Channel) bool { return c.Name == name })
				if i < 0 {
					t.Fatalf("нет канала %s", name)
				}
				return s.Channels[i]
			}
			resp, body := e.post(t, path, url.Values{"mode": {tt.mode}, "name": {"Hook"}})
			wantStatus(t, resp, body, http.StatusUnprocessableEntity)
			wantText(t, body, "Enter the webhook URL")
			resp, body = e.post(t, path, url.Values{"mode": {tt.mode}, "name": {"Hook"}, tt.mode: {tt.wrong}})
			wantStatus(t, resp, body, http.StatusUnprocessableEntity)
			wantText(t, body, tt.hint)
			if strings.Contains(body, tt.secret) {
				t.Fatal("секрет попал в страницу с ошибкой")
			}

			// The secret from a form with an error stays on the server.
			resp, body = e.post(t, path, url.Values{"mode": {tt.mode}, "name": {""}, tt.mode: {tt.hook}})
			wantStatus(t, resp, body, http.StatusUnprocessableEntity)
			if strings.Contains(body, tt.secret) {
				t.Fatal("секрет попал в страницу с ошибкой")
			}
			_, rest, _ := strings.Cut(body, `name="`+tt.mode+`_ref" value="`)
			ref, _, _ := strings.Cut(rest, `"`)
			resp, body = e.post(t, path, url.Values{"mode": {tt.mode}, "name": {"Hook"}, tt.mode + "_ref": {ref}})
			wantStatus(t, resp, body, http.StatusSeeOther)
			c := find("Hook")
			if c.URL != tt.saved || c.Type != tt.mode {
				t.Fatalf("сохранён канал %+v", c)
			}

			// An empty field keeps the current address, but only for the same service.
			edit := fmt.Sprintf("%s/%d", path, c.ID)
			_, body = get(t, e.srv.URL+edit, nil)
			wantText(t, body, `value="`+tt.mode+`" checked`, "Leave empty to keep the current one")
			if strings.Contains(body, tt.secret) {
				t.Fatal("секрет попал в форму")
			}
			resp, body = e.post(t, edit, url.Values{"mode": {tt.mode}, "name": {"Renamed"}})
			wantStatus(t, resp, body, http.StatusSeeOther)
			if c = find("Renamed"); c.URL != tt.saved {
				t.Error("прежний адрес потерян")
			}
			for _, mode := range []string{"telegram", "discord", "slack", "url"} {
				if mode != tt.mode {
					resp, body = e.post(t, edit, url.Values{"mode": {mode}, "name": {"Renamed"}, "chats": {"1"}})
					wantStatus(t, resp, body, http.StatusUnprocessableEntity)
				}
			}
			_, body = get(t, e.srv.URL+path, nil)
			wantText(t, body, tt.address)
			if strings.Contains(body, tt.secret) {
				t.Fatal("секрет попал в список каналов")
			}

			// The same address in the "Other address" field is recognized too.
			resp, body = e.post(t, path, url.Values{"mode": {"url"}, "name": {"Other"}, "url": {tt.hook}})
			wantStatus(t, resp, body, http.StatusSeeOther)
			if c = find("Other"); c.URL != tt.saved || c.Type != tt.mode {
				t.Errorf("сохранён канал %+v", c)
			}
		})
	}
}

func TestFindChats(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	e.addAlerts(t)
	ch := e.cfg.Get().Channels
	dialog := []string{"HX-Request", "true", "HX-Target", "dialog"}

	resp, body := e.post(t, "/admin/notify/chats", url.Values{"token": {""}}, dialog...)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "Enter the bot token first")

	// An empty field of a saved channel: the token is taken from the settings.
	resp, body = e.post(t, "/admin/notify/chats", url.Values{"id": {fmt.Sprint(ch[0].ID)}}, dialog...)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "@test_bot", "Messages received since the search started: <strong>0</strong>", `hx-trigger="every 1s"`)
	if e.chats.token != testToken || strings.Contains(body, testToken) {
		t.Error("токен не тот или попал в окно")
	}

	e.chats.list = notify.ChatList{ID: "s1", Bot: "test_bot", Version: 2, Chats: []notify.Chat{
		{ID: -100123, Title: "Семья <b>", Type: "supergroup", Messages: 3}, {ID: 42, Type: "private", Messages: 1}}}
	poll := map[string]string{"HX-Request": "true", "HX-Target": "chats"}
	resp, body = get(t, e.srv.URL+"/admin/notify/chats/s1?v=1", poll)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "-100123", "Семья &lt;b&gt;", "messages: 3", "Untitled", "Messages received since the search started: <strong>4</strong>", "?v=2")
	resp, body = get(t, e.srv.URL+"/admin/notify/chats/s1?v=2", poll)
	wantStatus(t, resp, body, http.StatusNoContent)
	_, body = get(t, e.srv.URL+"/admin/notify/chats/old?v=2", poll)
	wantText(t, body, "The search stopped")
	if strings.Contains(body, "every 1s") {
		t.Error("остановленный поиск продолжает опрос")
	}

	// Without JavaScript it is a separate page.
	resp, body = e.post(t, "/admin/notify/chats", url.Values{"token": {testToken}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	_, body = get(t, e.srv.URL+resp.Header.Get("Location"), nil)
	wantText(t, body, "Refresh", "-100123")
}

func TestGroupForm(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	e.addAlerts(t)
	s := e.cfg.Get()
	path := fmt.Sprintf("/admin/notify/groups/%d", s.Groups[0].ID)
	form := url.Values{"name": {"Родня"}, "channel": {fmt.Sprint(s.Channels[1].ID)}, "event": {"down", "up"},
		"quiet_from": {"25:00"}, "quiet_to": {"8:00"}, "quiet_mode": {"defer"}, "remind": {"1,5"}}
	resp, body := e.post(t, path, form)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Enter a time like 23:00", `value="25:00"`)
	form.Set("quiet_from", "23:00")
	resp, body = e.post(t, path, form)
	wantStatus(t, resp, body, http.StatusSeeOther)
	s = e.cfg.Get()
	g := s.Groups[0]
	if g.Name != "Родня" || g.QuietFrom != "23:00" || g.QuietTo != "08:00" || g.QuietMode != "defer" || g.RemindEvery != 90 ||
		!slices.Equal(g.Channels, []string{"Окружение"}) || !slices.Equal(s.Probes[0].Notify, []string{"Родня"}) {
		t.Errorf("группа %+v, проба пишет в %v", g, s.Probes[0].Notify)
	}
	_, body = get(t, e.srv.URL+path+"/delete", nil)
	wantText(t, body, "No one will be notified about these probes anymore: "+s.Probes[0].Name)
	resp, body = e.post(t, path+"/delete", nil)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if s = e.cfg.Get(); len(s.Groups) != 1 || len(s.Probes[0].Notify) != 0 {
		t.Error("группа удалена не полностью")
	}
}

// Slack has no messages without sound, so the digest is selected for its groups until the user decides otherwise.
func TestSlackGroupDigest(t *testing.T) {
	const digest, note = `value="defer" checked`, "Slack cannot receive messages silently"
	const slack = "slack://hook:T00000000-B00000000-ExampleSlackSecret0123456789@webhook"
	tests := []struct {
		name, url, saved string
		digest, mark     bool
	}{
		{"slack", slack, "", true, true},
		{"slack, выбрано без звука", slack, "silent", false, true},
		{"discord", "discord://Example-Secret@123456", "", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, "testdata/status.yaml", "")
			_, err := e.cfg.Update(context.Background(), func(s *config.Snapshot) error {
				s.Channels = []config.Channel{{Name: "Hook", URL: tt.url}}
				g := config.Group{Name: "Team", Channels: []string{"Hook"}, Events: []string{"down"}, QuietMode: tt.saved}
				if tt.saved != "" {
					g.QuietFrom, g.QuietTo = "23:00", "08:00"
				}
				s.Groups = []config.Group{g}
				for i := range s.Probes {
					s.Probes[i].Notify = nil
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			_, body := get(t, fmt.Sprintf("%s/admin/notify/groups/%d", e.srv.URL, e.cfg.Get().Groups[0].ID), nil)
			wantText(t, body, note)
			if strings.Contains(body, digest) != tt.digest || strings.Contains(body, "data-no-silent") != tt.mark {
				t.Errorf("сводка %v, отметка канала %v", strings.Contains(body, digest), strings.Contains(body, "data-no-silent"))
			}
			// A new group selects the only channel by itself.
			_, body = get(t, e.srv.URL+"/admin/notify/groups/new", nil)
			if strings.Contains(body, digest) != tt.mark {
				t.Errorf("новая группа: сводка %v", strings.Contains(body, digest))
			}
		})
	}
}

func TestImport(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	yaml, err := os.ReadFile("testdata/status.yaml")
	if err != nil {
		t.Fatal(err)
	}
	before := e.cfg.Get()
	field := func(body, name string) string {
		_, rest, _ := strings.Cut(body, `name="`+name+`" value="`)
		v, _, _ := strings.Cut(rest, `"`)
		return v
	}

	resp, body := e.upload(t, "/admin/import", url.Values{"mode": {"replace"}}, "bad.yaml", []byte("version: 1\nnope: 1\n"))
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	resp, body = e.upload(t, "/admin/import", url.Values{"mode": {"replace"}}, "", nil)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)

	resp, body = e.upload(t, "/admin/import", url.Values{"mode": {"replace"}}, "status.yaml", yaml)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "status.yaml", "Will be added", "Will be deleted", "Nothing changes until you confirm.")
	if e.cfg.Get().Rev != before.Rev || len(e.cfg.Get().Probes) != len(before.Probes) {
		t.Fatal("просмотр разницы изменил настройки")
	}

	// The settings were changed in another tab: the old diff must not be applied.
	ref, rev := field(body, "ref"), field(body, "rev")
	e.post(t, "/admin/sections", url.Values{"name": {"Новый"}})
	apply := url.Values{"mode": {"replace"}, "ref": {ref}, "rev": {rev}, "action": {"apply"}}
	resp, body = e.upload(t, "/admin/import", apply, "", nil)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "The settings changed while you were reviewing.")
	if len(e.cfg.Get().Probes) != 0 {
		t.Fatal("применено по устаревшей разнице")
	}
	apply.Set("rev", field(body, "rev"))
	wantText(t, body, "This import will overwrite settings.", "Will be deleted: section “Данные”")

	// Overwriting and deleting only after consent.
	resp, body = e.upload(t, "/admin/import", apply, "", nil)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "Overwrite settings?", "The previous values will not be kept.", `name="confirm" value="1"`)
	if len(e.cfg.Get().Probes) != 0 {
		t.Fatal("применено без согласия")
	}
	apply.Set("confirm", "1")
	resp, body = e.post(t, "/admin/import", apply)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if len(e.cfg.Get().Probes) == 0 {
		t.Error("импорт не применён")
	}
	resp, body = e.upload(t, "/admin/import", apply, "", nil)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity) // the file has already been used
}

func TestBackup(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	id := cardOf(t, e, "Nextcloud").ID
	e.upload(t, fmt.Sprintf("/admin/cards/%d", id), url.Values{"name": {"Nextcloud"}, "section": {fmt.Sprint(e.cfg.Get().Sections[0].ID)},
		"url": {"https://example.com"}, "icon": {"builtin:folder"}, "color": {"#a1dbff"}}, "a.svg",
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><path d="M0 0"/></svg>`))
	resp, body := get(t, e.srv.URL+"/admin/backup", nil)
	wantStatus(t, resp, body, http.StatusOK)
	zr, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.Name != store.FileName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		if err := os.WriteFile(filepath.Join(dir, f.Name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(names, []string{store.FileName, fmt.Sprintf("icons/card-%d.svg", id)}) {
		t.Errorf("в архиве %v", names)
	}
	st, err := store.Open(context.Background(), filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if s, err := st.LoadSnapshot(context.Background()); err != nil || s.CardCount() != e.cfg.Get().CardCount() {
		t.Errorf("копия базы: %v", err)
	}
}

func TestSettingsForm(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	form := url.Values{"title": {"Мой дом"}, "timezone": {"Asia/Tokyo"}, "theme": {"light"}, "interval": {"60"}, "domain_days": {"30"},
		"domain_check": {"1"}, "raw": {"2000"}, "hourly": {"365"}, "incidents": {"365"}}
	resp, body := e.post(t, "/admin/settings", form)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, `value="Мой дом"`, `value="2000"`)
	form.Set("raw", "30")
	resp, body = e.post(t, "/admin/settings", form)
	wantStatus(t, resp, body, http.StatusSeeOther)
	_, body = get(t, e.srv.URL+"/", nil)
	wantText(t, body, "Мой дом", `data-theme="light"`)
	if st := e.cfg.Get().Settings; st.RawDays() != 30 || st.Location().String() != "Asia/Tokyo" {
		t.Errorf("настройки %+v", st)
	}
}

// TestProbeCodesDomainGroups: codes with checkboxes, the domain with a switch, a group right from the probe form.
func TestProbeCodesDomainGroups(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	form := url.Values{"type": {"http"}, "name": {"Новая"}, "target": {"https://new.example.com"}, "timeout": {"5"}, "method": {"GET"}}
	resp, body := e.post(t, "/admin/probes", form)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Select at least one code", ` data-codes open>`)

	form["code"], form["codes"], form["new_group_on"] = []string{"200-299", "401"}, []string{"418"}, []string{"1"}
	resp, body = e.post(t, "/admin/probes", form)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Enter a group name", `name="new_group_on" value="1" checked`)
	form["new_group"] = []string{"Медиа"}
	resp, body = e.post(t, "/admin/probes", form)
	wantStatus(t, resp, body, http.StatusSeeOther)
	s := e.cfg.Get()
	p := s.Probes[len(s.Probes)-1]
	if p.HTTP.SuccessCodes != "200-299,401,418" || p.HTTP.Domain != "off" || !slices.Equal(p.Notify, []string{"Медиа"}) || len(s.Groups) != 1 {
		t.Errorf("проба %+v %+v, групп %d", p, p.HTTP, len(s.Groups))
	}

	form["domain_mode"] = []string{"custom"}
	path := fmt.Sprintf("/admin/probes/%d", p.ID)
	resp, body = e.post(t, path, form)
	wantStatus(t, resp, body, http.StatusUnprocessableEntity)
	wantText(t, body, "Enter a name like example.com")
	form["domain"] = []string{"Example.com"}
	resp, body = e.post(t, path, form)
	wantStatus(t, resp, body, http.StatusSeeOther)
	s = e.cfg.Get()
	if got := s.Probes[len(s.Probes)-1]; got.HTTP.Domain != "example.com" || len(s.Groups) != 1 {
		t.Errorf("домен %q, групп %d", got.HTTP.Domain, len(s.Groups))
	}

	// The group form has its probes checked; the members are changed there too.
	gpath := fmt.Sprintf("/admin/notify/groups/%d", s.Groups[0].ID)
	_, body = get(t, e.srv.URL+gpath, nil)
	wantText(t, body, fmt.Sprintf(`name="probe" value="%d" checked`, p.ID), "Probes in this group")
	resp, body = e.post(t, gpath, url.Values{"name": {"Медиа"}, "event": {"down"}, "members": {"1"}, "probe": {fmt.Sprint(s.Probes[0].ID)}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	s = e.cfg.Get()
	if !slices.Contains(s.Probes[0].Notify, "Медиа") || len(s.Probes[len(s.Probes)-1].Notify) != 0 {
		t.Errorf("состав группы: %v, %v", s.Probes[0].Notify, s.Probes[len(s.Probes)-1].Notify)
	}
}

// TestImportOnlyAdds checks that there is no warning if there is nothing to overwrite.
func TestImportOnlyAdds(t *testing.T) {
	e := newEnv(t, "testdata/mockup.yaml", "")
	yaml := []byte("version: 1\nprobes:\n  - {name: Новая, type: http, target: \"https://example.com\"}\n")
	resp, body := e.upload(t, "/admin/import", url.Values{"mode": {"merge"}, "action": {"apply"}, "rev": {fmt.Sprint(e.cfg.Get().Rev)}}, "a.yaml", yaml)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if len(e.cfg.Get().Probes) != 1 {
		t.Error("проба не добавлена")
	}
}

// TestAdminVersion checks that the version is visible at the bottom of the admin panel but not on public pages or the login page.
func TestAdminVersion(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	for _, tt := range []struct {
		path string
		want int
	}{{"/admin", 1}, {"/admin/settings", 1}, {"/", 0}, {"/status", 0}} {
		for _, view := range []string{"desktop", "mobile"} {
			for _, hx := range []string{"", "true"} {
				_, body := get(t, e.srv.URL+tt.path, map[string]string{"Cookie": "hw_view=" + view, "HX-Request": hx})
				if got := strings.Count(body, "Ductdash v9.8.7-test"); got != tt.want {
					t.Errorf("%s (%s, htmx %q): версия встречается %d раз, нужно %d", tt.path, view, hx, got, tt.want)
				}
			}
		}
	}
	resp, body := e.post(t, "/admin/settings/password", url.Values{"password": {"test-password"}, "password2": {"test-password"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	for _, hx := range []string{"", "true"} {
		resp, body = get(t, e.srv.URL+"/admin/login", map[string]string{"HX-Request": hx})
		wantStatus(t, resp, body, http.StatusOK)
		wantText(t, body, "Admin sign-in")
		if strings.Contains(body, "v9.8.7-test") {
			t.Errorf("страница входа (htmx %q) показывает версию", hx)
		}
	}
}
