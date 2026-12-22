package probe

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// startGRPC starts a gRPC server; withHealth=false means a server without the health service.
func startGRPC(t *testing.T, withHealth bool) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	if withHealth {
		h := health.NewServer()
		h.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
		h.SetServingStatus("svc", healthpb.HealthCheckResponse_SERVING)
		h.SetServingStatus("down", healthpb.HealthCheckResponse_NOT_SERVING)
		healthpb.RegisterHealthServer(s, h)
	}
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return l.Addr().String()
}

func mustGRPCCodes(names ...string) GRPCCodes {
	c, err := ParseGRPCCodes(names)
	if err != nil {
		panic(err)
	}
	return c
}

func TestGRPCCheck(t *testing.T) {
	healthy := startGRPC(t, true)
	bare := startGRPC(t, false)
	refused := closedAddr(t)

	tests := []struct {
		name     string
		o        GRPCOptions
		expired  bool
		step     time.Duration
		ok       bool
		degraded bool
		code     string
		err      string
	}{
		{name: "сервер SERVING", o: GRPCOptions{Target: healthy, Codes: mustGRPCCodes("OK")}, ok: true, code: "OK"},
		{name: "сервис SERVING", o: GRPCOptions{Target: healthy, Service: "svc", Codes: mustGRPCCodes("OK")}, ok: true, code: "OK"},
		{name: "OK, но NOT_SERVING", o: GRPCOptions{Target: healthy, Service: "down", Codes: mustGRPCCodes("OK")}, code: "OK", err: "NOT_SERVING"},
		{name: "* не спасает NOT_SERVING", o: GRPCOptions{Target: healthy, Service: "down", Codes: mustGRPCCodes("*")}, code: "OK", err: "NOT_SERVING"},
		{name: "неизвестный сервис", o: GRPCOptions{Target: healthy, Service: "nope", Codes: mustGRPCCodes("OK")}, code: "NOT_FOUND", err: "not a success code"},
		{name: "нет health-сервиса", o: GRPCOptions{Target: bare, Codes: mustGRPCCodes("OK")}, code: "UNIMPLEMENTED", err: "not a success code"},
		{name: "UNIMPLEMENTED отмечен", o: GRPCOptions{Target: bare, Codes: mustGRPCCodes("OK", "UNIMPLEMENTED")}, ok: true, code: "UNIMPLEMENTED"},
		{name: "* принимает ответ сервера", o: GRPCOptions{Target: bare, Codes: mustGRPCCodes("*")}, ok: true, code: "UNIMPLEMENTED"},
		{name: "* не превращает отказ соединения в успех", o: GRPCOptions{Target: refused, Codes: mustGRPCCodes("*")}, code: "UNAVAILABLE", err: "cannot connect"},
		{name: "UNAVAILABLE в кодах не спасает отказ соединения", o: GRPCOptions{Target: refused, Codes: mustGRPCCodes("UNAVAILABLE")}, code: "UNAVAILABLE", err: "cannot connect"},
		{name: "* не превращает таймаут в успех", o: GRPCOptions{Target: healthy, Codes: mustGRPCCodes("*")}, expired: true, code: "DEADLINE_EXCEEDED", err: "timeout"},
		{name: "медленный ответ", o: GRPCOptions{Target: healthy, Codes: mustGRPCCodes("OK"), Degraded: time.Second}, step: 2 * time.Second, ok: true, degraded: true, code: "OK"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := tt.o
			o.ProbeID = 3
			p, err := NewGRPC(o, steppingNow(tt.step))
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if tt.expired {
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			}
			r := p.Check(ctx)
			if r.ProbeID != 3 || r.OK != tt.ok || r.Degraded != tt.degraded || r.Code != tt.code {
				t.Errorf("результат %+v", r)
			}
			if tt.err == "" && r.Err != "" || !strings.Contains(r.Err, tt.err) {
				t.Errorf("ошибка %q, ожидалось «%s»", r.Err, tt.err)
			}
		})
	}
}
