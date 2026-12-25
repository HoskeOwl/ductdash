// Package web assembles the HTTP server: chi router, middleware, templates and static files.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/web/admin"
	"github.com/HoskeOwl/ductdash/internal/web/public"
)

// requestTimeout is the general request timeout.
const requestTimeout = 30 * time.Second

// Pinger checks that the database is available.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Tracker provides probe states for monitoring, the menu badge and SSE.
type Tracker interface {
	public.Tracker
	public.Subscriber
	admin.Tracker
}

// Runner reports that the probe scheduler is running.
type Runner interface {
	Running() bool
}

// Options holds the server dependencies.
type Options struct {
	DB        Pinger
	Config    *config.Holder
	Locales   *i18n.Catalog // nil means only the embedded languages
	Icons     icons.Dir
	Log       *slog.Logger
	Now       func() time.Time
	Clock     clock.Clock
	Tracker   Tracker
	Scheduler Runner
	Alerts    public.AlertSource // incidents and delivery failures for the banners
	Stats     public.StatsSource // statistics, incidents and domain expiry
	Admin     AdminOptions
	// Version is the application version at the bottom of the admin panel.
	Version string
	// DevDir is the repository root for -dev mode: templates and static files are read from disk.
	DevDir string
}

// AdminOptions holds the admin panel dependencies. Without Store the admin panel is not mounted.
type AdminOptions struct {
	Store      admin.Store
	NewProber  func(p config.Probe) (probe.Prober, error)
	Notifier   notify.Notifier
	Chats      admin.ChatFinder
	Getenv     func(string) string
	WakeOutbox func()
	Cleanup    func()
	Go         func(func(ctx context.Context))
	TempDir    string
}

// NewHandler assembles the router.
func NewHandler(o Options) (http.Handler, error) {
	if o.Clock == nil {
		o.Clock = clock.Real()
	}
	if o.Now == nil {
		o.Now = o.Clock.Now
	}
	if o.Locales == nil {
		o.Locales = i18n.Builtin()
	}
	tmplFS, staticFS, err := assetFS(o.DevDir)
	if err != nil {
		return nil, err
	}
	dev := o.DevDir != ""
	static := newStaticFiles(staticFS, dev)
	rnd, err := newRenderer(tmplFS, static, dev, o.Log, o.Version, o.Tracker.Attention,
		func() *i18n.Locale { return o.Locales.Pick(o.Config.Get().Settings.Language) })
	if err != nil {
		return nil, err
	}
	// The passwords work even without the admin panel routes.
	a := o.Admin
	adm := admin.New(admin.Options{Config: o.Config, Locales: o.Locales, Store: a.Store, Icons: o.Icons, Render: rnd, Log: o.Log, Clock: o.Clock,
		Tracker: o.Tracker, NewProber: a.NewProber, Notifier: a.Notifier, Chats: a.Chats, Getenv: a.Getenv,
		WakeOutbox: a.WakeOutbox, Cleanup: a.Cleanup, Go: a.Go, TempDir: a.TempDir})
	rnd.readOnly = adm.ReadOnly
	pub := &public.Handler{Access: adm, Config: o.Config, Locales: o.Locales, Icons: o.Icons, Render: rnd, Now: o.Now, Clock: o.Clock,
		Tracker: o.Tracker, Subs: o.Tracker, Alerts: o.Alerts, Stats: o.Stats, Log: o.Log}

	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.RealIP, logRequests(o.Log), middleware.Recoverer, securityHeaders)
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		// The menu on the page shows the number of problems, so it needs a login too.
		withPrefs(o.Config)(adm.RequireView(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			rnd.Render(w, req, http.StatusNotFound, "notfound", "", nil)
		}))).ServeHTTP(w, req)
	})

	// The SSE stream lives long, so the general timeout does not apply to it. It checks the login itself:
	// the password may change while the stream is open.
	r.With(withPrefs(o.Config)).Get("/events", pub.Events)
	if a.Store != nil {
		r.With(withPrefs(o.Config)).Route("/admin", func(r chi.Router) { adm.Routes(r, middleware.Timeout(requestTimeout)) })
	}
	r.Group(func(r chi.Router) {
		r.Use(middleware.Timeout(requestTimeout))
		r.Handle("/static/*", static)
		r.With(adm.RequireViewData).Get("/icons/{name}", serveIcon(o.Icons, o.Log))
		r.Get("/healthz", healthz(o.DB, o.Scheduler))
		r.Get("/health", health(o.DB, o.Scheduler, o.Tracker))
		r.Post("/prefs", handlePrefs)
		r.Group(func(r chi.Router) {
			r.Use(withPrefs(o.Config))
			adm.LoginRoutes(r)
			r.With(adm.RequireViewData).Get("/fragments/probes/{id}", pub.ProbeRow)
			r.Group(func(r chi.Router) {
				r.Use(adm.RequireView)
				r.Get("/", pub.Dashboard)
				r.Get("/status", pub.Status)
				r.Get("/probes/{id}", pub.Probe)
			})
		})
		r.With(adm.RequireViewData).Get("/api/v1/status", pub.API)
	})
	return r, nil
}

// assetFS returns the templates and static files: embedded or, in -dev mode, from disk.
func assetFS(devDir string) (tmpl, static fs.FS, err error) {
	if devDir == "" {
		tmpl, err = fs.Sub(assets, "templates")
		if err != nil {
			return nil, nil, fmt.Errorf("templates: %w", err)
		}
		static, err = fs.Sub(assets, "static")
		if err != nil {
			return nil, nil, fmt.Errorf("static files: %w", err)
		}
		return tmpl, static, nil
	}
	base := filepath.Join(devDir, "internal", "web")
	for _, d := range []string{"templates", "static"} {
		if st, err := os.Stat(filepath.Join(base, d)); err != nil || !st.IsDir() {
			return nil, nil, fmt.Errorf("-dev mode: directory %s not found, run from the repository root", filepath.Join(base, d))
		}
	}
	return os.DirFS(filepath.Join(base, "templates")), os.DirFS(filepath.Join(base, "static")), nil
}

// securityHeaders forbids embedding the pages and foreign scripts.
// style-src 'unsafe-inline' is needed for the tile color chosen by the user.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; "+
			"script-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

// logRequests writes a line about each request to slog. The query string is not logged.
func logRequests(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			log.LogAttrs(r.Context(), slog.LevelInfo, "http",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", ww.Status()),
				slog.Int("bytes", ww.BytesWritten()),
				slog.Duration("dur", time.Since(start)),
				slog.String("req_id", middleware.GetReqID(r.Context())),
			)
		})
	}
}

// healthz responds with 200 if the database is available and the scheduler is running.
func healthz(db Pinger, sched Runner) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if notHealthy(w, r, db, sched) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}
}

// notHealthy responds with 503 if Ductdash itself does not work.
func notHealthy(w http.ResponseWriter, r *http.Request, db Pinger, sched Runner) bool {
	fail := ""
	if err := db.Ping(r.Context()); err != nil {
		fail = "database unavailable"
	} else if sched != nil && !sched.Running() {
		fail = "scheduler is not running"
	}
	if fail == "" {
		return false
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "error": fail})
	return true
}

// healthSummary is the overall state of the probes. The endpoint is open even with a viewing password,
// so it has only numbers: no names, addresses or ids.
type healthSummary struct {
	Status string `json:"status"` // ok, degraded, down; error if Ductdash itself does not work
	Probes struct {
		Total    int `json:"total"`
		Up       int `json:"up"`
		Degraded int `json:"degraded"`
		Down     int `json:"down"`
		Paused   int `json:"paused"`
		Unknown  int `json:"unknown"` // not checked yet
	} `json:"probes"`
}

// health responds with the worst state among the probes. The code is 200 even if some are down:
// 503 means only that Ductdash itself does not work.
func health(db Pinger, sched Runner, tracker Tracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if notHealthy(w, r, db, sched) {
			return
		}
		out := healthSummary{Status: "ok"}
		n := &out.Probes
		for _, p := range tracker.All() {
			n.Total++
			switch p.Status {
			case state.Up:
				n.Up++
			case state.Degraded:
				n.Degraded++
			case state.Down:
				n.Down++
			case state.Paused:
				n.Paused++
			default:
				n.Unknown++
			}
		}
		switch {
		case n.Down > 0:
			out.Status = "down"
		case n.Degraded > 0:
			out.Status = "degraded"
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

// iconTypes are the allowed custom icon types by extension.
var iconTypes = map[string]string{
	".svg":  "image/svg+xml",
	".png":  "image/png",
	".webp": "image/webp",
	".ico":  "image/x-icon",
}

// serveIcon serves a custom card icon. The name is checked against the card-<id>.<ext> pattern,
// SVG is served with a CSP that forbids scripts and external resources.
func serveIcon(dir icons.Dir, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := chi.URLParam(r, "name")
		p, ok := dir.Path(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(p)
		if err != nil {
			if !os.IsNotExist(err) {
				log.ErrorContext(r.Context(), "reading icon", "name", name, "err", err)
			}
			http.NotFound(w, r)
			return
		}
		sum := sha256.Sum256(b)
		h := w.Header()
		ext := filepath.Ext(name)
		ct := iconTypes[ext]
		if ct == "" {
			ct = mime.TypeByExtension(ext)
		}
		h.Set("Content-Type", ct)
		h.Set("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
		if r.URL.Query().Get("v") != "" {
			h.Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "private, max-age=86400")
		}
		if ext == ".svg" {
			h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	}
}
