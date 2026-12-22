package probe

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testMux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "status: Healthy") })
	m.HandleFunc("/fail", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	m.HandleFunc("/redirect/{n}", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("n"))
		if n == 0 {
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		http.Redirect(w, r, "/redirect/"+strconv.Itoa(n-1), http.StatusFound)
	})
	m.HandleFunc("/headers", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != "secret" || r.Host != "svc.lan" || r.Method != http.MethodHead {
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	return m
}

// steppingNow is a clock that moves forward by step on every call.
func steppingNow(step time.Duration) func() time.Time {
	t := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	return func() time.Time {
		cur := t
		t = t.Add(step)
		return cur
	}
}

func mustCodes(s string) HTTPCodes {
	c, err := ParseHTTPCodes(s)
	if err != nil {
		panic(err)
	}
	return c
}

func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func TestHTTPCheck(t *testing.T) {
	srv := httptest.NewServer(testMux())
	defer srv.Close()
	refused := "http://" + closedAddr(t) + "/ok"
	tr := NewTransports()
	defer tr.CloseIdle()

	tests := []struct {
		name     string
		o        HTTPOptions
		expired  bool          // the context has already expired: timeout
		step     time.Duration // step of the fake clock: the latency
		ok       bool
		degraded bool
		code     string
		err      string
	}{
		{name: "200 в кодах", o: HTTPOptions{URL: srv.URL + "/ok"}, ok: true, code: "200"},
		{name: "503 не в кодах", o: HTTPOptions{URL: srv.URL + "/fail"}, code: "503", err: "is not a success code"},
		{name: "503 в явном списке", o: HTTPOptions{URL: srv.URL + "/fail", Codes: mustCodes("200,503")}, ok: true, code: "503"},
		{name: "* принимает 503", o: HTTPOptions{URL: srv.URL + "/fail", Codes: mustCodes("*")}, ok: true, code: "503"},
		{name: "* не превращает отказ соединения в успех", o: HTTPOptions{URL: refused, Codes: mustCodes("*")}, err: "connection refused"},
		{name: "* не превращает таймаут в успех", o: HTTPOptions{URL: srv.URL + "/ok", Codes: mustCodes("*")}, expired: true, err: "timeout"},
		{name: "таймаут", o: HTTPOptions{URL: srv.URL + "/ok"}, expired: true, err: "timeout"},
		{name: "текст найден", o: HTTPOptions{URL: srv.URL + "/ok", BodyContains: "Healthy"}, ok: true, code: "200"},
		{name: "текста нет", o: HTTPOptions{URL: srv.URL + "/ok", BodyContains: "Ready"}, code: "200", err: "does not contain “Ready”"},
		{name: "медленный ответ", o: HTTPOptions{URL: srv.URL + "/ok", Degraded: time.Second}, step: 2 * time.Second, ok: true, degraded: true, code: "200"},
		{name: "быстрый ответ", o: HTTPOptions{URL: srv.URL + "/ok", Degraded: 3 * time.Second}, step: 2 * time.Second, ok: true, code: "200"},
		{name: "порог выключен", o: HTTPOptions{URL: srv.URL + "/ok"}, step: time.Minute, ok: true, code: "200"},
		{name: "неудача не бывает медленной", o: HTTPOptions{URL: srv.URL + "/fail", Degraded: time.Second}, step: 2 * time.Second, code: "503", err: "success code"},
		{name: "редиректы не выполняются при 0", o: HTTPOptions{URL: srv.URL + "/redirect/0", MaxRedirects: 0}, code: "302", err: "not a success code"},
		{name: "302 в кодах при 0", o: HTTPOptions{URL: srv.URL + "/redirect/0", Codes: mustCodes("302")}, ok: true, code: "302"},
		{name: "редиректов в пределах лимита", o: HTTPOptions{URL: srv.URL + "/redirect/2", MaxRedirects: 3}, ok: true, code: "200"},
		{name: "слишком много редиректов", o: HTTPOptions{URL: srv.URL + "/redirect/2", MaxRedirects: 2}, code: "302", err: "too many redirects"},
		{name: "заголовки, Host и метод", o: HTTPOptions{URL: srv.URL + "/headers", Method: http.MethodHead,
			Headers: map[string]string{"X-Token": "secret", "host": "svc.lan"}}, ok: true, code: "200"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := tt.o
			o.ProbeID = 7
			if o.Codes.ranges == nil && !o.Codes.any {
				o.Codes = mustCodes("200-299")
			}
			p := NewHTTP(o, tr, steppingNow(tt.step))
			ctx := context.Background()
			if tt.expired {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			}
			r := p.Check(ctx)
			if r.ProbeID != 7 || r.OK != tt.ok || r.Degraded != tt.degraded || r.Code != tt.code {
				t.Errorf("результат %+v", r)
			}
			if tt.err == "" && r.Err != "" || !strings.Contains(r.Err, tt.err) {
				t.Errorf("ошибка %q, ожидалось «%s»", r.Err, tt.err)
			}
			if strings.Contains(r.Err, "127.0.0.1") || strings.Contains(r.Err, "secret") {
				t.Errorf("адрес или заголовок в тексте ошибки: %q", r.Err)
			}
		})
	}
}

func TestHTTPCheckTLS(t *testing.T) {
	srv := httptest.NewTLSServer(testMux())
	defer srv.Close()
	tr := NewTransports()
	defer tr.CloseIdle()
	tests := []struct {
		name string
		skip bool
		ok   bool
		err  string
	}{
		{"самоподписанный сертификат", false, false, "TLS error"},
		{"проверка выключена", true, true, ""},
	}
	for _, tt := range tests {
		p := NewHTTP(HTTPOptions{URL: srv.URL + "/ok", Codes: mustCodes("200"), TLSSkipVerify: tt.skip}, tr, nil)
		r := p.Check(context.Background())
		if r.OK != tt.ok || !strings.Contains(r.Err, tt.err) {
			t.Errorf("%s: %+v", tt.name, r)
		}
		if tt.ok && (r.CertUntil == nil || !r.CertUntil.Equal(srv.Certificate().NotAfter)) {
			t.Errorf("%s: срок сертификата %v", tt.name, r.CertUntil)
		}
	}
}
