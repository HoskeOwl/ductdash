// Package admin contains the admin panel handlers: cards, probes, notifications, import, settings and login.
package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// Renderer renders a page or one of its blocks in the markup variant of the request.
type Renderer interface {
	Render(w http.ResponseWriter, r *http.Request, status int, page, active string, data any)
	Fragment(r *http.Request, page, block string, data any) (string, error)
}

// Store is what the admin panel needs from the database besides the settings.
type Store interface {
	OpenAlerts(ctx context.Context) ([]store.DownAlert, []store.ChannelAlert, error)
	RecentNotifications(ctx context.Context, limit int) ([]store.RecentNotification, error)
	ClearChannelFailure(ctx context.Context, channelID int64, now time.Time) error
	SetPassword(ctx context.Context, hash string) error
	SetViewPassword(ctx context.Context, hash string) error
	CountOlder(ctx context.Context, c store.Cutoffs) (store.Counts, error)
	Size() int64
	Backup(ctx context.Context, dst string) error
}

// Tracker provides probe states and a signal to open pages.
type Tracker interface {
	Get(id int64) (state.ProbeView, bool)
	ReloadPages()
	Touch()
}

// ChatFinder finds chat ids by a bot token.
type ChatFinder interface {
	Start(ctx context.Context, token string) (notify.ChatList, error)
	Poll(ctx context.Context, id string) (notify.ChatList, bool)
}

// Options holds the admin panel dependencies.
type Options struct {
	Config    *config.Holder
	Locales   *i18n.Catalog
	Store     Store
	Icons     icons.Dir
	Render    Renderer
	Log       *slog.Logger
	Clock     clock.Clock
	Tracker   Tracker
	NewProber func(p config.Probe) (probe.Prober, error)
	Notifier  notify.Notifier
	Chats     ChatFinder
	Getenv    func(string) string
	// WakeOutbox asks the sender to process the queue right away.
	WakeOutbox func()
	// Cleanup asks to delete data older than the new retention periods without waiting for the hourly job.
	Cleanup func()
	// Go starts long-running work that ends through its context when the service stops.
	Go func(func(ctx context.Context))
	// TempDir is the directory for the temporary database copy during a backup.
	TempDir string
}

// Handler is the admin panel.
type Handler struct {
	Options
	// passwords lets through one password check or change at a time: brute force will not occupy all cores,
	// and the two passwords are always compared with the current ones.
	passwords sync.Mutex
	admins    sessions // logins with the admin password
	viewers   sessions // logins with the viewing password
	imports   stash[*importData]
	secrets   stash[string]
}

// New creates the admin panel.
func New(o Options) *Handler {
	if o.WakeOutbox == nil {
		o.WakeOutbox = func() {}
	}
	if o.Cleanup == nil {
		o.Cleanup = func() {}
	}
	if o.Getenv == nil {
		o.Getenv = func(string) string { return "" }
	}
	h := &Handler{Options: o}
	h.admins.now, h.viewers.now = o.Clock.Now, o.Clock.Now
	h.imports.now, h.secrets.now = o.Clock.Now, o.Clock.Now
	return h
}

// loc is the current site language.
func (h *Handler) loc() *i18n.Locale { return h.Locales.Pick(h.Config.Get().Settings.Language) }

// LoginRoutes adds the sign-in page for viewing. It accepts the admin password too.
func (h *Handler) LoginRoutes(r chi.Router) {
	r.Get("/login", h.viewLoginPage)
	r.With(h.checkOrigin).Post("/login", h.viewLogin)
}

// Routes adds the /admin/* routes. timeout is the general request timeout: it does not apply
// to the backup download.
func (h *Handler) Routes(r chi.Router, timeout func(http.Handler) http.Handler) {
	r.Use(h.checkOrigin, h.requireLogin)
	r.Get("/backup", h.backup)
	r.Group(func(r chi.Router) {
		r.Use(timeout)
		r.Get("/", h.index)
		r.Get("/login", h.loginPage)
		r.Post("/login", h.login)

		r.Get("/cards", h.cards)
		r.Post("/cards", h.cardSave)
		r.Get("/cards/new", h.cardForm)
		r.Post("/cards/preview", h.cardPreview)
		r.Post("/cards/reorder", h.reorder)
		r.Get("/cards/{id}", h.cardForm)
		r.Post("/cards/{id}", h.cardSave)
		r.Get("/cards/{id}/delete", h.cardDeletePage)
		r.Post("/cards/{id}/delete", h.cardDelete)
		r.Post("/sections", h.sectionSave)
		r.Post("/sections/{id}", h.sectionSave)
		r.Get("/sections/{id}/delete", h.sectionDeletePage)
		r.Post("/sections/{id}/delete", h.sectionDelete)

		r.Get("/probes", h.probes)
		r.Post("/probes", h.probeSave)
		r.Get("/probes/new", h.probeForm)
		r.Post("/probes/reorder", h.probeReorder)
		r.Post("/probes/form", h.probeSwitch)
		r.Post("/probes/check", h.probeCheck)
		r.Get("/probes/{id}", h.probeForm)
		r.Post("/probes/{id}", h.probeSave)
		r.Post("/probes/{id}/check", h.probeCheck)
		r.Post("/probes/{id}/pause", h.probePause(true))
		r.Post("/probes/{id}/resume", h.probePause(false))
		r.Get("/probes/{id}/delete", h.probeDeletePage)
		r.Post("/probes/{id}/delete", h.probeDelete)

		r.Post("/blocks", h.blockSave)
		r.Post("/blocks/{id}", h.blockSave)
		r.Get("/blocks/{id}/delete", h.blockDeletePage)
		r.Post("/blocks/{id}/delete", h.blockDelete)

		r.Get("/notify", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/admin/notify/channels", http.StatusSeeOther)
		})
		r.Get("/notify/channels", h.notifyPage)
		r.Post("/notify/channels", h.channelSave)
		r.Get("/notify/channels/new", h.channelForm)
		r.Get("/notify/channels/{id}", h.channelForm)
		r.Post("/notify/channels/{id}", h.channelSave)
		r.Post("/notify/channels/{id}/test", h.channelTest)
		r.Get("/notify/channels/{id}/delete", h.channelDeletePage)
		r.Post("/notify/channels/{id}/delete", h.channelDelete)
		r.Post("/notify/chats", h.chatsStart)
		r.Get("/notify/chats/{search}", h.chatsPoll)
		r.Get("/notify/groups", h.notifyPage)
		r.Post("/notify/groups", h.groupSave)
		r.Get("/notify/groups/new", h.groupForm)
		r.Get("/notify/groups/{id}", h.groupForm)
		r.Post("/notify/groups/{id}", h.groupSave)
		r.Get("/notify/groups/{id}/delete", h.groupDeletePage)
		r.Post("/notify/groups/{id}/delete", h.groupDelete)

		r.Get("/import", h.importPage)
		r.Post("/import", h.importPost)
		r.Get("/export", h.export)

		r.Get("/settings", h.settingsPage)
		r.Post("/settings", h.settingsSave)
		r.Post("/settings/estimate", h.settingsEstimate)
		r.Post("/settings/password", h.passwordSave)
		r.Post("/settings/view-password", h.viewPasswordSave)
	})
}

// update saves the settings and deletes from disk the custom icons that are no longer referenced:
// the card was deleted, the icon was replaced or switched back to a built-in one.
func (h *Handler) update(ctx context.Context, fn func(s *config.Snapshot) error) (*config.Snapshot, error) {
	var before map[string]bool
	next, err := h.Config.Update(ctx, func(s *config.Snapshot) error {
		before = ownIcons(s)
		return fn(s)
	})
	if err != nil {
		return nil, err
	}
	after := ownIcons(next)
	for name := range before {
		if !after[name] {
			if err := h.Icons.Remove(name); err != nil {
				h.Log.ErrorContext(ctx, "deleting icon", "name", name, "err", err)
			}
		}
	}
	return next, nil
}

func ownIcons(s *config.Snapshot) map[string]bool {
	m := map[string]bool{}
	for _, sec := range s.Sections {
		for _, c := range sec.Cards {
			if icons.IsOwnName(c.Icon) {
				m[c.Icon] = true
			}
		}
	}
	return m
}

// errNotFound means the item no longer exists: it was deleted in another tab.
var errNotFound = errors.New("not found")

// fail responds to an error that cannot be shown in a form.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errNotFound) {
		h.notFound(w, r)
		return
	}
	var bad badRequest
	if errors.As(err, &bad) {
		http.Error(w, h.loc().T(string(bad)), http.StatusBadRequest)
		return
	}
	h.Log.ErrorContext(r.Context(), "admin", "path", r.URL.Path, "err", err)
	http.Error(w, h.loc().T("Internal error"), http.StatusInternalServerError)
}

func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	if forDialog(r) {
		w.Header().Set("HX-Retarget", "#content")
	}
	h.Render.Render(w, r, http.StatusNotFound, "notfound", "admin", nil)
}

type badRequest string

func (b badRequest) Error() string { return string(b) }

// invalid shows the form with errors. The address in the browser does not change.
func (h *Handler) invalid(w http.ResponseWriter, r *http.Request, page, active string, data any) {
	w.Header().Set("HX-Push-Url", "false")
	h.Render.Render(w, r, http.StatusUnprocessableEntity, page, active, data)
}

// fragment responds with a single block of the page.
func (h *Handler) fragment(w http.ResponseWriter, r *http.Request, page, block string, data any) {
	s, err := h.Render.Fragment(r, page, block, data)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(s))
}

// isHTMX means the request came from htmx and expects a fragment.
func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-History-Restore-Request") != "true"
}

// forDialog means the response goes into a <dialog>.
func forDialog(r *http.Request) bool { return isHTMX(r) && r.Header.Get("HX-Target") == "dialog" }

func seeOther(w http.ResponseWriter, r *http.Request, to string) {
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// pathID reads {id}; for /new it returns 0.
func pathID(r *http.Request) (int64, bool) {
	s := chi.URLParam(r, "id")
	if s == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}

// byID finds an item by id.
func byID[T any](xs []T, id int64, get func(T) int64) int {
	if id == 0 {
		return -1
	}
	return slices.IndexFunc(xs, func(x T) bool { return get(x) == id })
}

func probeIDOf(p config.Probe) int64     { return p.ID }
func channelIDOf(c config.Channel) int64 { return c.ID }
func groupIDOf(g config.Group) int64     { return g.ID }
func sectionIDOf(s config.Section) int64 { return s.ID }

// findCard finds a card by id: the section index and the card index within it.
func findCard(s *config.Snapshot, id int64) (sec, card int, ok bool) {
	for i := range s.Sections {
		if j := byID(s.Sections[i].Cards, id, func(c config.Card) int64 { return c.ID }); j >= 0 {
			return i, j, true
		}
	}
	return 0, 0, false
}

// Confirm is a confirmation dialog. Without JavaScript the same markup opens as a page.
type Confirm struct {
	Title  string
	Text   string
	Action string
	Button string
	Back   string
	Hidden []HiddenField
}

// HiddenField is a value sent together with the confirmation.
type HiddenField struct{ Name, Value string }

func (h *Handler) confirm(w http.ResponseWriter, r *http.Request, active string, c Confirm) {
	if forDialog(r) {
		h.fragment(w, r, "admin/confirm", "confirm", c)
		return
	}
	h.Render.Render(w, r, http.StatusOK, "admin/confirm", active, c)
}

// Notice is a message above the form about the result of an action.
type Notice struct {
	Kind  string // info, up, degraded, down
	Title string
	Text  string
	Link  string
	Label string
}

func quoted(l *i18n.Locale, names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = l.T("“{name}”", "name", n)
	}
	return l.List(out)
}

// confirmOver asks for confirmation in response to a form submission: in a dialog over the form,
// or on a separate page without JavaScript.
func (h *Handler) confirmOver(w http.ResponseWriter, r *http.Request, active string, c Confirm) {
	if isHTMX(r) {
		// The form stays in place with the entered values, the response opens in a dialog over it.
		w.Header().Set("HX-Retarget", "#dialog")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Header().Set("HX-Push-Url", "false")
		h.fragment(w, r, "admin/confirm", "confirm", c)
		return
	}
	h.Render.Render(w, r, http.StatusOK, "admin/confirm", active, c)
}
