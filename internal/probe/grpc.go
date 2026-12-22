package probe

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// GRPCOptions holds the gRPC probe settings.
type GRPCOptions struct {
	ProbeID  int64
	Target   string // host:port
	Service  string // an empty string means the health of the whole server
	TLS      bool
	Codes    GRPCCodes
	Degraded time.Duration
}

// GRPC is a grpc.health.v1.Health/Check probe. The connection is created once.
type GRPC struct {
	o      GRPCOptions
	conn   *grpc.ClientConn
	health healthpb.HealthClient
	now    func() time.Time
}

// NewGRPC creates a probe. The connection is established lazily, on the first check.
func NewGRPC(o GRPCOptions, now func() time.Time) (*GRPC, error) {
	if now == nil {
		now = time.Now
	}
	creds := insecure.NewCredentials()
	if o.TLS {
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	conn, err := grpc.NewClient(o.Target, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, fmt.Errorf("gRPC client: %w", err)
	}
	return &GRPC{o: o, conn: conn, health: healthpb.NewHealthClient(conn), now: now}, nil
}

// Close closes the connection.
func (p *GRPC) Close() error { return p.conn.Close() }

// Check calls Health/Check. Success means the call code is one of the success codes and, for code OK,
// the response is also SERVING. An error without a server response (no connection, timeout, TLS)
// is a failure with any codes.
func (p *GRPC) Check(ctx context.Context) Result {
	start := p.now()
	r := Result{ProbeID: p.o.ProbeID, At: start}
	var pr peer.Peer
	resp, err := p.health.Check(ctx, &healthpb.HealthCheckRequest{Service: p.o.Service}, grpc.Peer(&pr))
	end := p.now()
	if ti, ok := pr.AuthInfo.(credentials.TLSInfo); ok && len(ti.State.PeerCertificates) > 0 {
		until := ti.State.PeerCertificates[0].NotAfter.UTC()
		r.CertUntil = &until
	}
	st := status.Convert(err)
	r.Code = GRPCCodeName(st.Code())
	switch {
	case err != nil && clientSide(ctx, err, &pr):
		r.Err = describeGRPC(ctx, st)
	case !p.o.Codes.Match(st.Code()):
		r.Err = "code " + r.Code + " is not a success code"
	case st.Code() == codes.OK && resp.GetStatus() != healthpb.HealthCheckResponse_SERVING:
		r.Err = "the service reports " + resp.GetStatus().String()
	default:
		r.OK = true
	}
	return finish(r, start, end, p.o.Degraded)
}

// clientSide reports that the error arose on the client rather than came from the server:
// the timeout expired or the call did not reach the server (there is no peer address).
func clientSide(ctx context.Context, err error, pr *peer.Peer) bool {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	return pr.Addr == nil
}

func describeGRPC(ctx context.Context, st *status.Status) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || st.Code() == codes.DeadlineExceeded {
		return "timeout"
	}
	if st.Code() == codes.Unavailable {
		return "cannot connect to the server"
	}
	return "call failed: " + GRPCCodeName(st.Code())
}
