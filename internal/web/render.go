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
	"strings"
	"sync"

	"github.com/HoskeOwl/ductdash/internal/dashboard"
)

//go:embed templates static
var assets embed.FS

// Варианты разметки.
const (
	ViewDesktop = "desktop"
	ViewMobile  = "mobile"
)

// partials — файлы с общими блоками, которые входят в каждую страницу.
var partials = []string{"layout.html", "nav.html", "parts.html"}

// Page — данные, общие для всех страниц, и данные самой страницы.
type Page struct {
	Theme     string // dark, light, auto
	View      string // desktop, mobile
	Mobile    bool
	ViewGuess bool   // вариант угадан сервером, скрипт может его поправить
	Active    string // пункт меню: dashboard, status, admin
	Path      string // путь текущей страницы для возврата после POST /prefs
	OOB       bool   // меню заменяется вне основной цели htmx
	Data      any
}

// renderer разбирает шаблоны один раз при старте, а в режиме -dev — на каждый запрос с диска.
type renderer struct {
	templates fs.FS
	static    *staticFiles
	dev       bool
	log       *slog.Logger

	mu    sync.Mutex
	cache map[string]*template.Template // ключ: страница.вариант
}

func newRenderer(templates fs.FS, static *staticFiles, dev bool, log *slog.Logger) (*renderer, error) {
	r := &renderer{templates: templates, static: static, dev: dev, log: log, cache: map[string]*template.Template{}}
	if dev {
		return r, nil
	}
	// Разбираем все страницы сразу, чтобы ошибка в шаблоне остановила запуск, а не запрос.
	pages, err := fs.Glob(templates, "*.html")
	if err != nil {
		return nil, fmt.Errorf("список шаблонов: %w", err)
	}
	for _, p := range pages {
		if isPartial(p) {
			continue
		}
		name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(p, ".html"), "."+ViewMobile), "."+ViewDesktop)
		for _, v := range []string{ViewDesktop, ViewMobile} {
			if _, err := r.lookup(name, v); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

func isPartial(name string) bool {
	for _, p := range partials {
		if p == name {
			return true
		}
	}
	return false
}

// lookup возвращает набор шаблонов страницы для варианта. Если файла варианта нет,
// берётся десктопный, затем общий <page>.html.
func (r *renderer) lookup(page, view string) (*template.Template, error) {
	key := page + "." + view
	if !r.dev {
		r.mu.Lock()
		t, ok := r.cache[key]
		r.mu.Unlock()
		if ok {
			return t, nil
		}
	}
	var file string
	for _, f := range []string{page + "." + view + ".html", page + "." + ViewDesktop + ".html", page + ".html"} {
		if _, err := fs.Stat(r.templates, f); err == nil {
			file = f
			break
		}
	}
	if file == "" {
		return nil, fmt.Errorf("нет шаблона страницы %q", page)
	}
	t, err := template.New(page).Funcs(r.funcs()).ParseFS(r.templates, append(append([]string{}, partials...), file)...)
	if err != nil {
		return nil, fmt.Errorf("шаблон %s: %w", file, err)
	}
	if !r.dev {
		r.mu.Lock()
		r.cache[key] = t
		r.mu.Unlock()
	}
	return t, nil
}

func (r *renderer) funcs() template.FuncMap {
	return template.FuncMap{
		"static": r.static.URL,
		"ui":     r.uiIcon,
		// tile передаёт в шаблон плитки карточку и вариант разметки.
		"tile": func(c dashboard.Card, mobile bool) map[string]any {
			return map[string]any{"Card": c, "Mobile": mobile}
		},
	}
}

// uiIcon вставляет значок интерфейса из static/ui. Файлы вшиты и доверены.
func (r *renderer) uiIcon(name string, size int) (template.HTML, error) {
	b, err := fs.ReadFile(r.static.fs, path.Join("ui", name+".svg"))
	if err != nil {
		return "", fmt.Errorf("значок %s: %w", name, err)
	}
	attrs := fmt.Sprintf(`<svg class="icon" aria-hidden="true" focusable="false" width="%d" height="%d" `, size, size)
	return template.HTML(strings.Replace(strings.TrimSpace(string(b)), "<svg ", attrs, 1)), nil //nolint:gosec
}

// Render пишет страницу. Для запроса htmx (кроме восстановления истории) отдаётся только содержимое.
func (r *renderer) Render(w http.ResponseWriter, req *http.Request, status int, page, active string, data any) {
	pr := prefsFrom(req.Context())
	p := Page{
		Theme:     pr.theme,
		View:      pr.view,
		Mobile:    pr.view == ViewMobile,
		ViewGuess: pr.guess,
		Active:    active,
		Path:      req.URL.Path,
		Data:      data,
	}
	block := "layout"
	if req.Header.Get("HX-Request") == "true" && req.Header.Get("HX-History-Restore-Request") != "true" {
		block, p.OOB = "partial", true
	}
	t, err := r.lookup(page, p.View)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, block, p); err != nil {
		r.fail(w, req, fmt.Errorf("страница %s: %w", page, err))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (r *renderer) fail(w http.ResponseWriter, req *http.Request, err error) {
	r.log.ErrorContext(req.Context(), "ошибка шаблона", "path", req.URL.Path, "err", err)
	http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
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
		return "", fmt.Errorf("статика %s: %w", name, err)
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
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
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
