package public

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/state"
)

// heartbeat — как часто в поток SSE пишется комментарий, чтобы соединение не закрыли.
const heartbeat = 25 * time.Second

// Subscriber — подписка на изменения проб.
type Subscriber interface {
	Subscribe() *state.Sub
	Unsubscribe(s *state.Sub)
}

// Events — поток SSE. События:
//
//	probe-{id}  готовый HTML строки мониторинга в варианте разметки этого подключения
//	attention   содержимое счётчика в меню
//	summary     строка под заголовком мониторинга
//	banners     баннеры над таблицей: упавшие пробы и недоставленные уведомления
//	reload      настройки изменились: открытая страница запрашивает себя заново
//
// При подключении сразу отправляется всё, чтобы после переподключения страница догнала изменения.
func (h *Handler) Events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	sub := h.Subs.Subscribe()
	defer h.Subs.Unsubscribe(sub)

	all := h.Tracker.All()
	ids := make([]int64, len(all))
	for i, p := range all {
		ids[i] = p.ProbeID
	}
	// banners — что уже показано в этом подключении: повторно тот же HTML не шлём.
	banners := noBanners
	if err := h.sendChanges(w, r, ids, true, &banners); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}

	tick := h.Clock.NewTimer(heartbeat)
	defer func() { tick.Stop() }()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C():
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			// В баннере стоит «не отвечает 3 минуты»: текст меняется и без событий.
			if err := h.sendBanners(w, r, &banners); err != nil {
				return
			}
			tick = h.Clock.NewTimer(heartbeat)
		case <-sub.Changes():
			if sub.TakeReload() {
				// Настройки изменились: страница сама запросит себя заново.
				if err := writeEvent(w, "reload", "1"); err != nil {
					return
				}
			}
			ids, statusChanged := sub.Take()
			if err := h.sendChanges(w, r, ids, statusChanged, &banners); err != nil {
				return
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

func (h *Handler) sendChanges(w io.Writer, r *http.Request, ids []int64, statusChanged bool, banners *string) error {
	for _, id := range ids {
		p, ok := h.Tracker.Get(id)
		if !ok {
			continue
		}
		row, err := h.Render.Fragment(r, "status", "probe-row", h.row(r.Context(), p))
		if err != nil {
			return err
		}
		if err := writeEvent(w, "probe-"+strconv.FormatInt(id, 10), row); err != nil {
			return err
		}
	}
	if !statusChanged {
		return nil
	}
	badge, err := h.Render.Fragment(r, "status", "nav-badge", h.Tracker.Attention())
	if err != nil {
		return err
	}
	if err := writeEvent(w, "attention", badge); err != nil {
		return err
	}
	if err := writeEvent(w, "summary", html.EscapeString(Summary(h.loc(), h.Tracker.All()))); err != nil {
		return err
	}
	return h.sendBanners(w, r, banners)
}

// noBanners — в подключение ещё ничего не отправлялось.
const noBanners = "\x00"

// sendBanners отправляет баннеры, если они отличаются от last.
func (h *Handler) sendBanners(w io.Writer, r *http.Request, last *string) error {
	s, err := h.bannersHTML(r)
	if err != nil {
		return err
	}
	if s == *last {
		return nil
	}
	*last = s
	return writeEvent(w, "banners", s)
}

// writeEvent пишет событие SSE. Каждая строка данных идёт отдельным полем data.
func writeEvent(w io.Writer, name, data string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "event: %s\n", name)
	for _, line := range strings.Split(strings.TrimRight(data, "\n"), "\n") {
		b.WriteString("data: ")
		b.WriteString(strings.TrimRight(line, "\r"))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	_, err := io.WriteString(w, b.String())
	return err
}
