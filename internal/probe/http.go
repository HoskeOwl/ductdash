package probe

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"syscall"
	"time"
)

// maxBody — сколько байт тела читается для проверки текста.
const maxBody = 64 << 10

// errTooManyRedirects — цепочка редиректов длиннее max_redirects.
var errTooManyRedirects = errors.New("too many redirects")

// Transports — общие на все HTTP-пробы транспорты: обычный и без проверки сертификата.
type Transports struct {
	verify   *http.Transport
	insecure *http.Transport
}

// NewTransports создаёт общие транспорты. Прокси из окружения не используется:
// пробы ходят к сервисам локальной сети напрямую.
func NewTransports() *Transports {
	mk := func(skip bool) *http.Transport {
		return &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   2,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
			TLSClientConfig:       &tls.Config{InsecureSkipVerify: skip}, //nolint:gosec // включается в пробе явно
		}
	}
	return &Transports{verify: mk(false), insecure: mk(true)}
}

// CloseIdle закрывает простаивающие соединения.
func (t *Transports) CloseIdle() {
	t.verify.CloseIdleConnections()
	t.insecure.CloseIdleConnections()
}

// HTTPOptions — настройки HTTP-пробы.
type HTTPOptions struct {
	ProbeID       int64
	URL           string
	Method        string
	Headers       map[string]string
	Codes         HTTPCodes
	BodyContains  string
	Degraded      time.Duration // 0 — порог выключен
	MaxRedirects  int           // 0 — не следовать редиректам
	TLSSkipVerify bool
}

// HTTP — проба HTTP(S).
type HTTP struct {
	o      HTTPOptions
	client *http.Client
	now    func() time.Time
}

// NewHTTP создаёт пробу. now задаёт часы для времени проверки и отклика.
func NewHTTP(o HTTPOptions, t *Transports, now func() time.Time) *HTTP {
	if o.Method == "" {
		o.Method = http.MethodGet
	}
	if now == nil {
		now = time.Now
	}
	tr := t.verify
	if o.TLSSkipVerify {
		tr = t.insecure
	}
	max := o.MaxRedirects
	c := &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if max == 0 {
				return http.ErrUseLastResponse
			}
			if len(via) > max {
				return errTooManyRedirects
			}
			return nil
		},
	}
	return &HTTP{o: o, client: c, now: now}
}

// Check выполняет запрос. Таймаут берётся из ctx и покрывает всю цепочку редиректов.
func (p *HTTP) Check(ctx context.Context) Result {
	start := p.now()
	r := Result{ProbeID: p.o.ProbeID, At: start}
	req, err := http.NewRequestWithContext(ctx, p.o.Method, p.o.URL, nil)
	if err != nil {
		r.Err = "invalid address"
		return finish(r, start, p.now(), 0)
	}
	req.Header.Set("User-Agent", "Ductdash")
	for k, v := range p.o.Headers {
		if http.CanonicalHeaderKey(k) == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if resp != nil {
			r.Code = strconv.Itoa(resp.StatusCode)
		}
		r.Err = describeErr(ctx, err)
		return finish(r, start, p.now(), 0)
	}
	defer resp.Body.Close()
	r.Code = strconv.Itoa(resp.StatusCode)
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		until := resp.TLS.PeerCertificates[0].NotAfter.UTC()
		r.CertUntil = &until
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		r.Err = describeErr(ctx, err)
		return finish(r, start, p.now(), 0)
	}
	end := p.now()
	switch {
	case !p.o.Codes.Match(resp.StatusCode):
		r.Err = "code " + r.Code + " is not a success code"
	case p.o.BodyContains != "" && !bytes.Contains(body, []byte(p.o.BodyContains)):
		r.Err = fmt.Sprintf("the response does not contain “%s”", p.o.BodyContains)
	default:
		r.OK = true
	}
	return finish(r, start, end, p.o.Degraded)
}

// describeErr переводит ошибку клиента в короткую причину без адреса запроса.
func describeErr(ctx context.Context, err error) string {
	var (
		ue      *url.Error
		dnsErr  *net.DNSError
		uaErr   x509.UnknownAuthorityError
		hostErr x509.HostnameError
		invErr  x509.CertificateInvalidError
		recErr  tls.RecordHeaderError
		certErr *tls.CertificateVerificationError
	)
	switch {
	case errors.Is(err, errTooManyRedirects):
		return errTooManyRedirects.Error()
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "check canceled"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection closed unexpectedly"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "host unreachable"
	case errors.As(err, &dnsErr):
		return "name not found in DNS"
	case errors.As(err, &hostErr):
		return "TLS error: the certificate was issued for a different name"
	case errors.As(err, &uaErr):
		return "TLS error: the certificate is signed by an unknown authority"
	case errors.As(err, &invErr):
		if invErr.Reason == x509.Expired {
			return "TLS error: the certificate has expired"
		}
		return "TLS error: the certificate is invalid"
	case errors.As(err, &certErr):
		return "TLS error: the certificate failed verification"
	case errors.As(err, &recErr):
		return "TLS error: the server did not respond over TLS"
	case errors.As(err, &ue):
		// В url.Error есть адрес запроса, его не показываем.
		return "connection error: " + ue.Err.Error()
	}
	return "connection error: " + err.Error()
}
