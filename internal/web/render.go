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

// Markup variants.
const (
	ViewDesktop = "desktop"
	ViewMobile  = "mobile"
)

// partials are the files with shared blocks included in every page.
var partials = []string{"layout.html", "nav.html", "parts.html", "probe_parts.html"}

// fragments are the fragments in two markup variants (<name>.desktop.html, <name>.mobile.html).
// They are included in every page in the variant of the request and rendered separately for SSE.
var fragments = []string{"probe_row", "nav_badge"}

// adminPartials are the shared blocks of the admin panel. They are included only in admin/* pages.
var adminPartials = []string{"admin_shell.html", "admin_fields.html"}

// Page holds the data shared by all pages and the data of the page itself.
type Page struct {
	Theme     string // dark, light, auto
	View      string // desktop, mobile
	Mobile    bool
	ViewGuess bool   // the variant was guessed by the server, the script may correct it
	Active    string // menu item: dashboard, status, admin
	Sub       string // admin section: index, cards, probes, notify, import, settings
	Path      string // path of the current page, to return to after POST /prefs
	OOB       bool   // the menu is replaced outside the main htmx target
	ReadOnly  bool   // a login for viewing: no links and buttons of the admin panel
	Attention int    // probes in DOWN and DEGRADED: the badge next to "Monitoring"
	Lang      string // language code for <html lang>
	Dir       string // ltr, rtl
	Data      any
}

// renderer parses templates once at startup, and in -dev mode on every request from disk.
type renderer struct {
	templates fs.FS
	static    *staticFiles
	dev       bool
	log       *slog.Logger
	version   string // application version at the bottom of the admin panel
	attention func() int
	readOnly  func(*http.Request) bool // nil means everyone sees the links to the admin panel
	locale    func() *i18n.Locale      // current site language

	mu    sync.Mutex
	cache map[string]*template.Template // key: page.variant
	lang  *i18n.Locale                  // the language of the templates in cache
}

func newRenderer(templates fs.FS, static *staticFiles, dev bool, log *slog.Logger, version string, attention func() int, locale func() *i18n.Locale) (*renderer, error) {
	if attention == nil {
		attention = func() int { return 0 }
	}
	r := &renderer{templates: templates, static: static, dev: dev, log: log, version: version, attention: attention, locale: locale, cache: map[string]*template.Template{}}
	if dev {
		return r, nil
	}
	// We parse all pages at once so that a template error stops the startup, not a request.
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
	// The parsed pages take about 5 MB, while usually only one or two of them are opened, in a single variant.
	// So the check does not keep them in memory: a page is parsed again on the first request.
	clear(r.cache)
	return r, nil
}

func isPartial(name string) bool {
	return slices.Contains(partials, name) || slices.Contains(adminPartials, name)
}

// lookup returns the template set of a page for a variant. If there is no file for the variant,
// the desktop one is used, then the shared <page>.html. Translations are inserted by template functions, so
// a set belongs to one language: after a language change the parsed templates are not needed.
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
		if r.lang == l { // the language may have changed while the template was being parsed
			r.cache[key] = t
		}
		r.mu.Unlock()
	}
	return t, nil
}

// variantFile finds the variant file: <name>.<view>.html, then the desktop one, then the shared one.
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
		// t translates a string, tsplit a string with markup inside it.
		"t":       l.T,
		"tsplit":  l.Split,
		"static":  r.static.URL,
		"ui":      r.uiIcon,
		"version": func() string { return r.version },
		// tile passes the card and the markup variant to the tile template.
		"tile": func(c dashboard.Card, mobile bool) map[string]any {
			return map[string]any{"Card": c, "Mobile": mobile}
		},
		"field": func(f *admin.Form, size, name, label string, opts ...string) (admin.Field, error) {
			return admin.NewField(l, f, size, name, label, opts...)
		},
		"types": func() []admin.GroupChoice {
			return []admin.GroupChoice{{Value: config.ProbeHTTP, Name: "HTTP"}, {Value: config.ProbeGRPC, Name: "gRPC", Checked: true}}
		},
		// link is an admin menu item, move is a pair of order arrows.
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

// uiIcon inserts an interface icon from static/ui. The files are embedded and trusted.
func (r *renderer) uiIcon(name string, size int) (template.HTML, error) {
	b, err := fs.ReadFile(r.static.fs, path.Join("ui", name+".svg"))
	if err != nil {
		return "", fmt.Errorf("ui icon %s: %w", name, err)
	}
	attrs := fmt.Sprintf(`<svg class="icon" aria-hidden="true" focusable="false" width="%d" height="%d" `, size, size)
	return template.HTML(strings.Replace(strings.TrimSpace(string(b)), "<svg ", attrs, 1)), nil //nolint:gosec
}

// Render writes a page. active is the menu item, with the section for the admin panel: admin/cards.
// For an htmx request (except history restoration) only the contents are returned.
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
		ReadOnly:  r.readOnly != nil && r.readOnly(req),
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
	h.Set("Content-Language", l.Code) // the script uses it to notice a language change
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// Fragment renders a single block of the page template in the markup variant of the request.
// It is needed for SSE and /fragments: the same fragment as in the first render.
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

// statusClass is the suffix of the CSS class and the status icon.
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

// statusWord is the word on the badge from design.md.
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

// staticFiles serves embedded static files with an ETag and a version in the URL.
type staticFiles struct {
	fs  fs.FS
	dev bool

	mu     sync.Mutex
	hashes map[string]string
}

func newStaticFiles(fsys fs.FS, dev bool) *staticFiles {
	return &staticFiles{fs: fsys, dev: dev, hashes: map[string]string{}}
}

// hash returns the first 12 characters of the file's sha256. In -dev mode it is not cached.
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

// URL returns the address of a static file with a content-based version.
func (s *staticFiles) URL(name string) (string, error) {
	h, err := s.hash(name)
	if err != nil {
		return "", fmt.Errorf("static file %s: %w", name, err)
	}
	return "/static/" + name + "?v=" + h, nil
}

// ServeHTTP serves a static file. Directories are not listed.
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
		// Fonts are referenced from fonts.css without a version: cached for a day with an ETag check.
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	http.ServeContent(w, r, name, st.ModTime(), rs)
}
