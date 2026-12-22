package scheduler

import (
	"fmt"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
)

// NewFactory returns a factory of real HTTP and gRPC probes with shared transports.
func NewFactory(tr *probe.Transports, now func() time.Time) ProberFactory {
	return func(p config.Probe) (probe.Prober, error) {
		switch p.Type {
		case config.ProbeHTTP:
			spec := config.HTTPSpec{}
			if p.HTTP != nil {
				spec = *p.HTTP
			}
			codesStr := spec.SuccessCodes
			if codesStr == "" {
				codesStr = config.DefaultHTTPCodes
			}
			codes, err := probe.ParseHTTPCodes(codesStr)
			if err != nil {
				return nil, fmt.Errorf("success codes: %w", err)
			}
			redirects := config.DefaultMaxRedirects
			if spec.MaxRedirects != nil {
				redirects = *spec.MaxRedirects
			}
			return probe.NewHTTP(probe.HTTPOptions{
				ProbeID:       p.ID,
				URL:           p.Target,
				Method:        spec.Method,
				Headers:       spec.Headers,
				Codes:         codes,
				BodyContains:  spec.BodyContains,
				Degraded:      time.Duration(spec.DegradedMS) * time.Millisecond,
				MaxRedirects:  redirects,
				TLSSkipVerify: spec.TLSSkipVerify,
			}, tr, now), nil
		case config.ProbeGRPC:
			spec := config.GRPCSpec{}
			if p.GRPC != nil {
				spec = *p.GRPC
			}
			names := spec.SuccessCodes
			if len(names) == 0 {
				names = []string{config.DefaultGRPCCode}
			}
			codes, err := probe.ParseGRPCCodes(names)
			if err != nil {
				return nil, fmt.Errorf("success codes: %w", err)
			}
			return probe.NewGRPC(probe.GRPCOptions{
				ProbeID:  p.ID,
				Target:   p.Target,
				Service:  spec.Service,
				TLS:      spec.TLS,
				Codes:    codes,
				Degraded: time.Duration(spec.DegradedMS) * time.Millisecond,
			}, now)
		}
		return nil, fmt.Errorf("unknown probe type %q", p.Type)
	}
}
