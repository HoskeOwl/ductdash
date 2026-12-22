package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// history writes checks to the database through a real writer and to the tracker: 60 fast successes and 6 failures.
func (e *env) history(t *testing.T, name string, cert time.Time) int64 {
	t.Helper()
	id := e.probeID(t, name)
	w := e.st.NewResultWriter(e.clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.tracker.SetPersister(w)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	for i := range 66 {
		e.clk.Advance(time.Minute)
		r := probe.Result{ProbeID: id, At: e.clk.Now(), OK: i < 60, Latency: 40 * time.Millisecond, Code: "200", CertUntil: &cert}
		if !r.OK {
			r.Code, r.Err, r.Latency, r.CertUntil = "", "<timeout>", 5*time.Second, nil
		}
		e.tracker.Record(r)
	}
	cancel()
	<-done
	if _, err := e.st.UpdateAlerts(context.Background(), func(tx *store.AlertTx) error {
		_, err := tx.CreateIncident(context.Background(), store.Incident{ProbeID: id, Kind: store.IncidentDown,
			StartedAt: e.clk.Now().Add(-3 * time.Minute), Cause: "timeout"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestProbePage(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	id := e.history(t, "Paperless", e.clk.Now().AddDate(0, 0, 12))
	path := "/probes/" + strconv.FormatInt(id, 10)

	for _, view := range []string{"desktop", "mobile"} {
		hdr := map[string]string{"Cookie": "hw_view=" + view}
		resp, body := get(t, e.srv.URL+path, hdr)
		wantStatus(t, resp, body, http.StatusOK)
		wantText(t, body, `<h1 class="page-title">Paperless</h1>`, "HTTP · http://127.0.0.1:18181/ok", "90.90%", "40 ms",
			"Last 50 checks", "Successful: 44, of which slow: 0. Failed: 6", "Show all 50", "&lt;timeout&gt;",
			"Today, ", "Ongoing, 3 min", "Last 30 days: 1 incident, 3 minutes of downtime.", "Failures before down", "3 in a row", "12 days",
			`action="/admin/probes/`+strconv.FormatInt(id, 10)+`/check"`, `name="back" value="probe"`)
		if n := strings.Count(body, ">Failure</span>"); n != 6 {
			t.Errorf("%s: неудач в списке %d", view, n)
		}
		if n := strings.Count(body, `class="bar bar-`); n != 50 {
			t.Errorf("%s: полосок %d", view, n)
		}
		if n := strings.Count(body, ">Success</span>"); n != 4 {
			t.Errorf("%s: успехов в коротком списке %d", view, n)
		}
		_, body = get(t, e.srv.URL+path+"?all=1", hdr)
		if n := strings.Count(body, ">Success</span>"); n != 44 || strings.Contains(body, "Show all") {
			t.Errorf("%s: успехов в полном списке %d", view, n)
		}
	}

	// An update request gets only the updatable part and the status badge.
	_, body := get(t, e.srv.URL+path, map[string]string{"HX-Request": "true", "HX-Target": "probe-live"})
	wantText(t, body, `id="probe-live"`, `id="probe-chip" class="chip-slot" hx-swap-oob="true"`)
	if strings.Contains(body, "<h1") || strings.Contains(body, `id="nav"`) {
		t.Error("в обновлении лишние части страницы")
	}

	// The same numbers in the monitoring table.
	_, body = get(t, e.srv.URL+"/status", nil)
	row := body[strings.Index(body, `<tr id="probe-`+strconv.FormatInt(id, 10)+`"`):]
	wantText(t, row[:strings.Index(row, "</tr>")], "90.90%", "1 · 3 min", `<span class="term">`, "12 days")

	resp, body := get(t, e.srv.URL+"/probes/"+strconv.FormatInt(e.probeID(t, "Immich"), 10), nil)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "This probe has not been checked yet.", "No data yet.", "—")
	for _, p := range []string{"/probes/999", "/probes/x"} {
		if resp, _ := get(t, e.srv.URL+p, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: код %d", p, resp.StatusCode)
		}
	}
}

func TestProbePageActions(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	id := e.probeID(t, "Paperless")
	resp, body := e.post(t, fmt.Sprintf("/admin/probes/%d/pause", id), url.Values{"back": {"probe"}})
	wantStatus(t, resp, body, http.StatusSeeOther)
	if to := resp.Header.Get("Location"); to != fmt.Sprintf("/probes/%d", id) {
		t.Errorf("возврат на %s", to)
	}
	_, body = get(t, e.srv.URL+fmt.Sprintf("/probes/%d", id), nil)
	wantText(t, body, "Resume", "Paused", "This probe is paused.")
	resp, body = e.post(t, fmt.Sprintf("/admin/probes/%d/check", id), nil, "HX-Request", "true", "HX-Target", "check")
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "Code 200, 38 ms")
}

func TestAPIStatus(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	if _, err := e.cfg.Update(context.Background(), func(s *config.Snapshot) error {
		for i := range s.Probes {
			if s.Probes[i].Name == "Paperless" {
				s.Probes[i].HTTP.Headers = map[string]string{"Authorization": testToken}
				s.Probes[i].HTTP.Domain = "docs.example.com"
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	until := e.clk.Now().AddDate(0, 0, 214)
	if err := e.st.SaveDomain(context.Background(), store.Domain{Name: "example.com", ExpiresAt: &until}); err != nil {
		t.Fatal(err)
	}
	e.history(t, "Paperless", until)
	resp, body := get(t, e.srv.URL+"/api/v1/status", nil)
	wantStatus(t, resp, body, http.StatusOK)
	if strings.Contains(body, testToken) || strings.Contains(body, "127.0.0.1") {
		t.Error("в ответе адрес или заголовок пробы")
	}
	var v struct {
		Attention int
		Probes    []struct {
			Name      string
			Status    state.Status
			LatencyMS *int64 `json:"latency_ms"`
			Uptime    map[string]*float64
			P95       *int64 `json:"p95_ms"`
			Incidents *struct {
				Count    int
				Downtime int `json:"downtime_s"`
			} `json:"incidents_30d"`
			Domain *struct{ Name, Until string }
		}
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Attention != 1 || len(v.Probes) != 13 {
		t.Fatalf("%v: %s", err, body)
	}
	for _, p := range v.Probes {
		switch p.Name {
		case "Paperless":
			if p.Status != state.Down || p.LatencyMS != nil || *p.P95 != 40 || *p.Uptime["24h"] < 90.9 || *p.Uptime["30d"] > 90.92 ||
				p.Incidents.Count != 1 || p.Incidents.Downtime != 180 || p.Domain.Name != "example.com" || p.Domain.Until == "" {
				t.Errorf("%s", body)
			}
		case "Immich":
			if p.Status != state.Unknown || p.Uptime["24h"] != nil || p.P95 != nil || p.Incidents != nil || p.Domain != nil {
				t.Errorf("проба без данных: %+v", p)
			}
		}
	}
}

// TestRetentionConfirm checks that shortening the rollup retention also asks for confirmation, and the cleanup starts right away.
func TestRetentionConfirm(t *testing.T) {
	e := newEnv(t, "testdata/status.yaml", "")
	e.history(t, "Paperless", e.clk.Now())
	if err := e.st.Rollup(context.Background(), e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(40 * 24 * time.Hour)
	form := url.Values{"title": {"Дом"}, "timezone": {"UTC"}, "theme": {"dark"}, "interval": {"60"}, "domain_days": {"30"},
		"raw": {"30"}, "hourly": {"30"}, "incidents": {"365"}}
	resp, body := e.post(t, "/admin/settings", form)
	wantStatus(t, resp, body, http.StatusOK)
	wantText(t, body, "This will delete 66 checks older than 30 days and 1 hourly summary older than 30 days.")
	if e.cleanups != 0 {
		t.Error("очистка до подтверждения")
	}
	form.Set("confirm", "1")
	resp, body = e.post(t, "/admin/settings", form)
	wantStatus(t, resp, body, http.StatusSeeOther)
	if e.cleanups != 1 || e.cfg.Get().Settings.HourlyDays() != 30 {
		t.Errorf("очисток %d", e.cleanups)
	}
}
