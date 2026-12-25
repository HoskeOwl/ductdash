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

// heartbeat is how often a comment is written to the SSE stream so that the connection is not closed.
const heartbeat = 25 * time.Second

// Subscriber provides a subscription to probe changes.
type Subscriber interface {
	Subscribe() *state.Sub
	Unsubscribe(s *state.Sub)
}

// Events is the SSE stream. Events:
//
//	probe-{id}  ready HTML of a monitoring row in the markup variant of this connection
//	attention   contents of the menu badge
//	summary     the line under the monitoring heading
//	banners     banners above the table: probes that are down and undelivered notifications
//	reload      the settings have changed: the open page requests itself again
//
// If the login is over or the password has changed, the stream sends reload and ends: the page requests itself
// again and gets to the sign-in page instead of showing old statuses.
//
// On connection everything is sent at once, so that after a reconnect the page catches up with the changes.
func (h *Handler) Events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if !h.Access.CanView(r) {
		_ = signedOut(w)
		return
	}
	sub := h.Subs.Subscribe()
	defer h.Subs.Unsubscribe(sub)

	all := h.Tracker.All()
	ids := make([]int64, len(all))
	for i, p := range all {
		ids[i] = p.ProbeID
	}
	// banners is what this connection already shows: we do not send the same HTML again.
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
			if !h.Access.CanView(r) {
				_ = signedOut(w)
				return
			}
			// The banner says "not responding for 3 minutes": the text changes even without events.
			if err := h.sendBanners(w, r, &banners); err != nil {
				return
			}
			tick = h.Clock.NewTimer(heartbeat)
		case <-sub.Changes():
			if !h.Access.CanView(r) {
				_ = signedOut(w)
				return
			}
			if sub.TakeReload() {
				// The settings have changed: the page will request itself again.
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

// signedOut is the last event of a stream without a login. A page that does not react to reload
// connects again no more often than once a minute.
func signedOut(w io.Writer) error {
	if _, err := io.WriteString(w, "retry: 60000\n"); err != nil {
		return err
	}
	return writeEvent(w, "reload", "1")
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

// noBanners means nothing has been sent to the connection yet.
const noBanners = "\x00"

// sendBanners sends the banners if they differ from last.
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

// writeEvent writes an SSE event. Each line of data goes in its own data field.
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
