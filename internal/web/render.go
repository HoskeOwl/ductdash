package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/dashboard"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/web/admin"
)

//go:embed templates static
var assets embed.FS

// Варианты разметки.
const (
	ViewDesktop = "desktop"
	ViewMobile  = "mobile"
)

// partials — файлы с общими блоками, которые входят в каждую страницу.
var partials = []string{"layout.html", "nav.html", "parts.html", "probe_parts.html"}

// fragments — фрагменты в двух вариантах разметки (<имя>.desktop.html, <имя>.mobile.html).
// Входят в каждую страницу в варианте запроса и рисуются отдельно для SSE.
var fragments = []string{"probe_row", "nav_badge"}

// adminPartials — общие блоки админки. Входят только в страницы admin/*.
var adminPartials = []string{"admin_shell.html", "admin_fields.html"}

// Page — данные, общие для всех страниц, и данные самой страницы.
type Page struct {
	Theme     string // dark, light, auto
	View      string // desktop, mobile
	Mobile    bool
	ViewGuess bool   // вариант угадан сервером, скрипт может его поправить
	Active    string // пункт меню: dashboard, status, admin
	Sub       string // раздел админки: index, cards, probes, notify, import, settings
	Path      string // путь текущей страницы для возврата после POST /prefs
	OOB       bool   // меню заменяется вне основной цели htmx
	Attention int    // проб в DOWN и DEGRADED: счётчик у пункта «Мониторинг»
	Lang      string // код языка для <html lang>
	Dir       string // ltr, rtl
	Data      any
}

// renderer разбирает шаблоны один раз при старте, а в режиме -dev — на каждый запрос с диска.
type renderer struct {
	templates fs.FS
	static    *staticFiles
	dev       bool
	log       *slog.Logger
	version   string // версия приложения внизу админки
	attention func() int
	locale    func() *i18n.Locale // язык сайта сейчас

	mu    sync.Mutex
	cache map[string]*template.Template // ключ: страница.вариант
	lang  *i18n.Locale                  // на каком языке шаблоны в cache
}

func newRenderer(templates fs.FS, static *staticFiles, dev bool, log *slog.Logger, version string, attention func() int, locale func() *i18n.Locale) (*renderer, error) {
	if attention == nil {
		attention = func() int { return 0 }
	}
	r := &renderer{templates: templates, static: static, dev: dev, log: log, version: version, attention: attention, locale: locale, cache: map[string]*template.Template{}}
	if dev {
		return r, nil
	}
	// Разбираем все страницы сразу, чтобы ошибка в шаблоне остановила запуск, а не запрос.
	pages, err := fs.Glob(templates, "*.html")
	if err != nil {
		return nil, fmt.Errorf("listing templates: %w", err)
	}
	adminPages, err := fs.Glob(templates, "admin/*.html")
	if err != nil {
		return nil, fmt.Errorf("listing templates: %w", err)
	}
	pages = append(pages, adminPages...)
	for _, p := range pages {
		name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(p, ".html"), "."+ViewMobile), "."+ViewDesktop)
		if isPartial(p) || slices.Contains(fragments, name) {
			continue
		}
		for _, v := range []string{ViewDesktop, ViewMobile} {
			if _, err := r.lookup(locale(), name, v); err != nil {
				return nil, err
			}
		}
	}
	// Разобранные страницы занимают около 5 МБ, а открывают из них обычно одну-две в одном варианте.
	// Поэтому проверка не оставляет их в памяти: страница разберётся заново при первом запросе.
	clear(r.cache)
	return r, nil
}

func isPartial(name string) bool {
	return slices.Contains(partials, name) || slices.Contains(adminPartials, name)
}

// lookup возвращает набор шаблонов страницы для варианта. Если файла варианта нет,
// берётся десктопный, затем общий <page>.html. Переводы подставляются функциями шаблона, поэтому
// набор принадлежит одному языку: после смены языка разобранные шаблоны не нужны.
func (r *renderer) lookup(l *i18n.Locale, page, view string) (*template.Template, error) {
	key := page + "." + view
	if !r.dev {
		r.mu.Lock()
		if r.lang != l {
			clear(r.cache)
			r.lang = l
		}
		t, ok := r.cache[key]
		r.mu.Unlock()
		if ok {
			return t, nil
		}
	}
	file := r.variantFile(page, view)
	if file == "" {
		return nil, fmt.Errorf("no template for page %q", page)
	}
	files := append([]string{}, partials...)
	for _, f := range fragments {
		ff := r.variantFile(f, view)
		if ff == "" {
			return nil, fmt.Errorf("no template for fragment %q", f)
		}
		files = append(files, ff)
	}
	if strings.HasPrefix(page, "admin/") {
		files = append(files, adminPartials...)
	}
	t, err := template.New(page).Funcs(r.funcs(l)).ParseFS(r.templates, append(files, file)...)
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", file, err)
	}
	if !r.dev {
		r.mu.Lock()
		if r.lang == l { // язык могли сменить, пока шаблон разбирался
			r.cache[key] = t
		}
		r.mu.Unlock()
	}
	return t, nil
}

// variantFile ищет файл варианта: <name>.<view>.html, затем десктопный, затем общий.
func (r *renderer) variantFile(name, view string) string {
	for _, f := range []string{name + "." + view + ".html", name + "." + ViewDesktop + ".html", name + ".html"} {
		if _, err := fs.Stat(r.templates, f); err == nil {
			return f
		}
	}
	return ""
}

func (r *renderer) funcs(l *i18n.Locale) template.FuncMap {
	return template.FuncMap{
		// t переводит строку, tsplit — строку, внутри которой стоит разметка.
		"t":       l.T,
		"tsplit":  l.Split,
		"static":  r.static.URL,
		"ui":      r.uiIcon,
		"version": func() string { return r.version },
		// tile передаёт в шаблон плитки карточку и вариант разметки.
		"tile": func(c dashboard.Card, mobile bool) map[string]any {
			return map[string]any{"Card": c, "Mobile": mobile}
		},
		"field": func(f *admin.Form, size, name, label string, opts ...string) (admin.Field, error) {
			return admin.NewField(l, f, size, name, label, opts...)
		},
		"types": func() []admin.GroupChoice {
			return []admin.GroupChoice{{Value: config.ProbeHTTP, Name: "HTTP"}, {Value: config.ProbeGRPC, Name: "gRPC", Checked: true}}
		},
		// link — пункт меню админки, move — пара стрелок порядка.
		"link": func(p Page, href, sub, text string) map[string]any {
			return map[string]any{"Href": href, "Text": text, "Active": p.Sub == sub}
		},
		"move": func(kind string, id int64, first, last bool, name string) map[string]any {
			return map[string]any{"ID": fmt.Sprintf("%s-%d", kind, id), "First": first, "Last": last, "Name": name}
		},
		"statusClass": statusClass,
		"statusWord":  func(s state.Status) string { return statusWord(l, s) },
		"statusIcon":  func(s state.Status) string { return "status-" + statusClass(s) },
	}
}

// uiIcon вставляет значок интерфейса из static/ui. Файлы вшиты и доверены.
func (r *renderer) uiIcon(name string, size int) (template.HTML, error) {
	b, err := fs.ReadFile(r.static.fs, path.Join("ui", name+".svg"))
	if err != nil {
		return "", fmt.Errorf("ui icon %s: %w", name, err)
	}
	attrs := fmt.Sprintf(`<svg class="icon" aria-hidden="true" focusable="false" width="%d" height="%d" `, size, size)
	return template.HTML(strings.Replace(strings.TrimSpace(string(b)), "<svg ", attrs, 1)), nil //nolint:gosec
}

// Render пишет страницу. active — пункт меню, для админки с разделом: admin/cards. Для запроса htmx (кроме восстановления истории) отдаётся только содержимое.
func (r *renderer) Render(w http.ResponseWriter, req *http.Request, status int, page, active string, data any) {
	pr := prefsFrom(req.Context())
	active, sub, _ := strings.Cut(active, "/")
	l := r.locale()
	p := Page{
		Lang:      l.Code,
		Dir:       l.Dir,
		Sub:       sub,
		Theme:     pr.theme,
		View:      pr.view,
		Mobile:    pr.view == ViewMobile,
		ViewGuess: pr.guess,
		Active:    active,
		Path:      req.URL.Path,
		Attention: r.attention(),
		Data:      data,
	}
	block := "layout"
	if req.Header.Get("HX-Request") == "true" && req.Header.Get("HX-History-Restore-Request") != "true" {
		block, p.OOB = "partial", true
	}
	t, err := r.lookup(l, page, p.View)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, block, p); err != nil {
		r.fail(w, req, fmt.Errorf("page %s: %w", page, err))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", l.Code) // по нему скрипт замечает смену языка
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// Fragment рисует один блок шаблона страницы в варианте разметки запроса.
// Нужен для SSE и /fragments: тот же фрагмент, что и при первой отрисовке.
func (r *renderer) Fragment(req *http.Request, page, block string, data any) (string, error) {
	t, err := r.lookup(r.locale(), page, prefsFrom(req.Context()).view)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, block, data); err != nil {
		return "", fmt.Errorf("fragment %s/%s: %w", page, block, err)
	}
	return buf.String(), nil
}

// statusClass — суффикс CSS-класса и значка состояния.
func statusClass(s state.Status) string {
	switch s {
	case state.Up:
		return "up"
	case state.Degraded:
		return "degraded"
	case state.Down:
		return "down"
	case state.Paused:
		return "paused"
	}
	return "unknown"
}

// statusWord — слово на плашке из design.md.
func statusWord(l *i18n.Locale, s state.Status) string {
	switch s {
	case state.Up:
		return l.T("status|Up")
	case state.Degraded:
		return l.T("status|Slow")
	case state.Down:
		return l.T("status|Down")
	case state.Paused:
		return l.T("status|Paused")
	}
	return l.T("No data")
}

func (r *renderer) fail(w http.ResponseWriter, req *http.Request, err error) {
	r.log.ErrorContext(req.Context(), "template error", "path", req.URL.Path, "err", err)
	http.Error(w, r.locale().T("Internal error"), http.StatusInternalServerError)
}

// staticFiles отдаёт вшитую статику с ETag и версией в URL.
type staticFiles struct {
	fs  fs.FS
	dev bool

	mu     sync.Mutex
	hashes map[string]string
}

func newStaticFiles(fsys fs.FS, dev bool) *staticFiles {
	return &staticFiles{fs: fsys, dev: dev, hashes: map[string]string{}}
}

// hash возвращает первые 12 символов sha256 файла. В режиме -dev не кэшируется.
func (s *staticFiles) hash(name string) (string, error) {
	if !s.dev {
		s.mu.Lock()
		h, ok := s.hashes[name]
		s.mu.Unlock()
		if ok {
			return h, nil
		}
	}
	b, err := fs.ReadFile(s.fs, name)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:6])
	if !s.dev {
		s.mu.Lock()
		s.hashes[name] = h
		s.mu.Unlock()
	}
	return h, nil
}

// URL возвращает адрес файла статики с версией по содержимому.
func (s *staticFiles) URL(name string) (string, error) {
	h, err := s.hash(name)
	if err != nil {
		return "", fmt.Errorf("static file %s: %w", name, err)
	}
	return "/static/" + name + "?v=" + h, nil
}

// ServeHTTP отдаёт файл статики. Каталоги не листаются.
func (s *staticFiles) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(r.URL.Path, "/static/")), "/")
	st, err := fs.Stat(s.fs, name)
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	h, err := s.hash(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.fs.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("ETag", `"`+h+`"`)
	switch {
	case s.dev:
		w.Header().Set("Cache-Control", "no-cache")
	case r.URL.Query().Get("v") == h:
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		// Шрифты подключаются из fonts.css без версии: кэш на сутки с проверкой по ETag.
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	http.ServeContent(w, r, name, st.ModTime(), rs)
}
