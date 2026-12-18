package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthURL(t *testing.T) {
	for _, tc := range []struct{ addr, want string }{
		{":8080", "http://127.0.0.1:8080/healthz"},
		{"0.0.0.0:80", "http://127.0.0.1:80/healthz"},
		{"[::]:8080", "http://[::1]:8080/healthz"},
		{"192.168.1.5:9000", "http://192.168.1.5:9000/healthz"},
		{"localhost:8080", "http://localhost:8080/healthz"},
		{"8080", ""},
	} {
		got, err := healthURL(tc.addr)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("healthURL(%q) = %q, %v; нужно %q", tc.addr, got, err, tc.want)
		}
	}
}

func TestCheckHealth(t *testing.T) {
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte("планировщик не работает"))
	}))
	if err := checkHealth(context.Background(), srv.URL); err != nil {
		t.Errorf("здоровый сервер: %v", err)
	}
	code = http.StatusServiceUnavailable
	if err := checkHealth(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "планировщик не работает") {
		t.Errorf("больной сервер: %v", err)
	}
	srv.Close()
	if err := checkHealth(context.Background(), srv.URL); err == nil {
		t.Error("остановленный сервер прошёл проверку")
	}
}
