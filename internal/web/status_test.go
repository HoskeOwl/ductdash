package web

import (
	"bufio"
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// probeID finds a probe id by name.
func (e *env) probeID(t *testing.T, name string) int64 {
	t.Helper()
	for _, p := range e.snap.Probes {
		if p.Name == name {
			return p.ID
		}
	}
	t.Fatalf("нет пробы %q", name)
	return 0
}

// feed runs a series of checks through the tracker: o is a fast success, s is a slow one, f is a failure.
func (e *env) feed(t *testing.T, name, seq string) {
	t.Helper()
	id := e.probeID(t, name)
	for _, c := range seq {
		e.clk.Advance(time.Minute)
		r := probe.Result{ProbeID: id, At: e.clk.Now(), Latency: 38 * time.Millisecond, Code: "200"}
		switch c {
		case 'o':
			r.OK = true
		case 's':
			r.OK, r.Degraded, r.Latency = true, true, 1900*time.Millisecond
		default:
			r.Code, r.Err = "", "timeout"
		}
		e.tracker.Record(r)
	}
}

// mockupStates has the states from the mockup: 9 are up, 2 need attention, 1 is paused, 1 is not checked.
func mockupStates(t *testing.T, e *env) {
	t.Helper()
	e.feed(t, "Vaultwarden", "offf")
	e.feed(t, "Nextcloud", "sss")
	for _, n := range []string{"Paperless", "Home Assistant", "Роутер", "Pi-hole", "NAS", "Jellyfin", "Immich", "Navidrome", "Бэкап-сервис"} {
		e.feed(t, n, "o")
	}
}

func TestStatusPage(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	mockupStates(t, e)

	tests := []struct {
		name    string
		hdr     map[string]string
		want    []string
		order   []string // rows in this order
		notWant []string
	}{
		{
			name: "десктоп",
			want: []string{
				"13 probes: 9 up, 2 need attention, 1 paused, 1 not checked yet",
				`<table class="t t-status" aria-label="Probe statistics">`,
				`sse-connect="/events"`, `hx-ext="sse"`, "js/htmx-ext-sse.min.js",
				`sse-swap="probe-` + strconv.FormatInt(e.probeID(t, "Vaultwarden"), 10) + `" hx-target="this" hx-swap="outerHTML"`,
				`<span class="badge">`, `2<span class="sr"> need attention</span>`,
				`<span class="chip chip-down">`, "Down", "Slow", "No data", "Paused", "Up",
				"Uptime 24 h", "Incidents 30 d", "Warnings are sent 14 and 30 days before, respectively.", `href="/admin/probes"`, `aria-current="page">`,
			},
			order:   []string{"Vaultwarden", "Nextcloud", "Audiobookshelf", "Gitea", "Paperless", "Home Assistant", "Роутер", "Pi-hole", "NAS", "Jellyfin"},
			notWant: []string{"probes-m", "Full version", "block-row", "Other probes"},
		},
		{
			name: "телефон",
			hdr:  map[string]string{"Cookie": "hw_view=mobile"},
			want: []string{
				`<ul class="probes-m" aria-label="Probe statistics">`, `<li id="probe-`, `<span class="badge-m">2`,
				`<header class="top-m">`, "Uptime 24 h", "Full version",
			},
			order:   []string{"Vaultwarden", "Nextcloud", "Audiobookshelf", "Gitea", "Paperless"},
			notWant: []string{"<table", "Other probes"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := get(t, e.srv.URL+"/status", tt.hdr)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("статус %d", resp.StatusCode)
			}
			for _, w := range tt.want {
				if !strings.Contains(body, w) {
					t.Errorf("нет %q", w)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(body, w) {
					t.Errorf("лишнее %q", w)
				}
			}
			pos := -1
			for _, n := range tt.order {
				i := strings.Index(body, ">"+n+"</a>")
				if i < pos {
					t.Errorf("%s стоит не на своём месте", n)
				}
				pos = i
			}
		})
	}

	// The badge is visible in the menu and on the home page, and a probe without data has no metrics on phones.
	_, body := get(t, e.srv.URL+"/", nil)
	if !strings.Contains(body, `2<span class="sr"> need attention</span>`) {
		t.Error("на главной нет счётчика")
	}
	_, body = get(t, e.srv.URL+"/status", map[string]string{"Cookie": "hw_view=mobile"})
	li := body[strings.Index(body, ">Audiobookshelf</a>"):]
	li = li[:strings.Index(li, "</li>")]
	if strings.Contains(li, "probe-m-stats") {
		t.Error("у непроверенной пробы есть показатели")
	}
}

func TestStatusEmpty(t *testing.T) {
	e := newEnv(t, "", "")
	_, body := get(t, e.srv.URL+"/status", nil)
	for _, w := range []string{"No probes yet", "Add your first probe", `href="/admin/probes/new"`} {
		if !strings.Contains(body, w) {
			t.Errorf("нет %q", w)
		}
	}
	if strings.Contains(body, `class="badge"`) {
		t.Error("счётчик без проблемных проб")
	}
}

func TestProbeRowFragment(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	e.feed(t, "Vaultwarden", "offf")
	id := strconv.FormatInt(e.probeID(t, "Vaultwarden"), 10)
	tests := []struct {
		path   string
		hdr    map[string]string
		status int
		want   string
	}{
		{"/fragments/probes/" + id, nil, http.StatusOK, `<tr id="probe-` + id + `"`},
		{"/fragments/probes/" + id, map[string]string{"Cookie": "hw_view=mobile"}, http.StatusOK, `<li id="probe-` + id + `"`},
		{"/fragments/probes/999", nil, http.StatusNotFound, ""},
		{"/fragments/probes/x", nil, http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		resp, body := get(t, e.srv.URL+tt.path, tt.hdr)
		if resp.StatusCode != tt.status || !strings.Contains(body, tt.want) {
			t.Errorf("%s: %d %s", tt.path, resp.StatusCode, body)
		}
		if tt.status == http.StatusOK && (strings.Contains(body, "<html") || !strings.Contains(body, "Down")) {
			t.Errorf("%s: не фрагмент строки: %s", tt.path, body)
		}
	}
}

type sseEvent struct{ name, data string }

// readEvents reads SSE events into a channel until the stream closes.
func readEvents(resp *http.Response) <-chan sseEvent {
	c := make(chan sseEvent, 64)
	go func() {
		defer close(c)
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" {
					c <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				if ev.data != "" {
					ev.data += "\n"
				}
				ev.data += strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return c
}

// waitEvent waits for an event with the given name and text. The wait is limited by the request context.
func waitEvent(t *testing.T, c <-chan sseEvent, name, contains string) sseEvent {
	t.Helper()
	for ev := range c {
		if ev.name == name && strings.Contains(ev.data, contains) {
			return ev
		}
	}
	t.Fatalf("не пришло событие %s с %q", name, contains)
	return sseEvent{}
}

// TestEventsDown checks that a probe becomes DOWN after three failures, and the row and the badge come over SSE.
func TestEventsDown(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	e.feed(t, "Paperless", "o")
	id := strconv.FormatInt(e.probeID(t, "Paperless"), 10)

	tests := []struct {
		view, row, badge string
	}{
		{"desktop", `<tr id="probe-` + id + `"`, `<span class="badge">`},
		{"mobile", `<li id="probe-` + id + `"`, `<span class="badge-m">`},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	streams := map[string]<-chan sseEvent{}
	for _, tt := range tests {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/events", nil)
		req.Header.Set("Cookie", "hw_view="+tt.view)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("Content-Type %q", ct)
		}
		c := readEvents(resp)
		// On connection the current state arrives: the probe row and an empty badge.
		waitEvent(t, c, "probe-"+id, "Up")
		waitEvent(t, c, "summary", "13 probes")
		streams[tt.view] = c
	}

	e.feed(t, "Paperless", "ff")
	e.feed(t, "Paperless", "f")
	for _, tt := range tests {
		c := streams[tt.view]
		row := waitEvent(t, c, "probe-"+id, "Down")
		if !strings.Contains(row.data, tt.row) || !strings.Contains(row.data, `hx-swap="outerHTML"`) {
			t.Errorf("%s: строка %s", tt.view, row.data)
		}
		badge := waitEvent(t, c, "attention", "1")
		if !strings.Contains(badge.data, tt.badge) || !strings.Contains(badge.data, "need attention") {
			t.Errorf("%s: счётчик %s", tt.view, badge.data)
		}
		waitEvent(t, c, "summary", "1 needs attention")
	}
}

// TestBanners checks that a banner is visible when the page opens, and a new one comes over SSE without a reload.
func TestBanners(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	c := readEvents(resp)
	if ev := waitEvent(t, c, "banners", ""); ev.data != "" {
		t.Errorf("баннеры без сбоев: %s", ev.data)
	}

	if _, err := e.st.UpdateAlerts(ctx, func(tx *store.AlertTx) error {
		_, err := tx.CreateIncident(ctx, store.Incident{ProbeID: e.probeID(t, "Paperless"), Kind: store.IncidentDown,
			StartedAt: e.clk.Now(), Cause: "<b>сбой</b>"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.tracker.Touch()
	want := []string{`class="banner banner-down"`, "Paperless has been down for less than a minute.", "&lt;b&gt;сбой&lt;/b&gt;, three failures in a row."}
	ev := waitEvent(t, c, "banners", want[1])
	for _, view := range []string{"desktop", "mobile"} {
		_, body := get(t, e.srv.URL+"/status", map[string]string{"Cookie": "hw_view=" + view})
		for _, w := range append(want, `sse-swap="banners"`) {
			if !strings.Contains(body, w) {
				t.Errorf("%s: нет %q", view, w)
			}
		}
	}
	for _, w := range want {
		if !strings.Contains(ev.data, w) {
			t.Errorf("SSE: нет %q в %s", w, ev.data)
		}
	}
}
