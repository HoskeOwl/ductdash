// Package public — хендлеры публичных страниц: главная, мониторинг, поток SSE.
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

// Renderer рисует страницу в выбранном для запроса варианте и теме.
type Renderer interface {
	Render(w http.ResponseWriter, r *http.Request, status int, page, active string, data any)
	// Fragment рисует один блок шаблона страницы в варианте разметки запроса.
	Fragment(r *http.Request, page, block string, data any) (string, error)
}

// Handler — публичные страницы.
type Handler struct {
	Config  *config.Holder
	Locales *i18n.Catalog
	Icons   icons.Dir
	Render  Renderer
	Now     func() time.Time
	Clock   clock.Clock
	Tracker Tracker
	Subs    Subscriber
	Alerts  AlertSource // nil — без баннеров
	Stats   StatsSource // nil — без статистики
	Log     *slog.Logger

	cache statsCache
}

// loc — язык сайта сейчас. Поток SSE живёт долго, поэтому язык берётся перед каждой отрисовкой.
func (h *Handler) loc() *i18n.Locale { return h.Locales.Pick(h.Config.Get().Settings.Language) }

// Dashboard — главная: разделы и карточки-ссылки.
func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) {
	v := dashboard.Build(h.loc(), h.Config.Get(), h.Icons, h.Now())
	h.Render.Render(w, r, http.StatusOK, "dashboard", "dashboard", v)
}
