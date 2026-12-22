// Package public contains the public page handlers: home page, monitoring, SSE stream.
package public

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/HoskeOwl/ductdash/internal/clock"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/dashboard"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
)

// Renderer renders a page in the variant and theme selected for the request.
type Renderer interface {
	Render(w http.ResponseWriter, r *http.Request, status int, page, active string, data any)
	// Fragment renders a single block of the page template in the markup variant of the request.
	Fragment(r *http.Request, page, block string, data any) (string, error)
}

// Handler serves the public pages.
type Handler struct {
	Config  *config.Holder
	Locales *i18n.Catalog
	Icons   icons.Dir
	Render  Renderer
	Now     func() time.Time
	Clock   clock.Clock
	Tracker Tracker
	Subs    Subscriber
	Alerts  AlertSource // nil means no banners
	Stats   StatsSource // nil means no statistics
	Log     *slog.Logger

	cache statsCache
}

// loc is the current site language. The SSE stream lives long, so the language is taken before each render.
func (h *Handler) loc() *i18n.Locale { return h.Locales.Pick(h.Config.Get().Settings.Language) }

// Dashboard is the home page: sections and link cards.
func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) {
	v := dashboard.Build(h.loc(), h.Config.Get(), h.Icons, h.Now())
	h.Render.Render(w, r, http.StatusOK, "dashboard", "dashboard", v)
}
