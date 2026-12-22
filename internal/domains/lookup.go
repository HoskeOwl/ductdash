package domains

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// Date sources.
	SourceRDAP  = "rdap"
	SourceWHOIS = "whois"

	defaultBootstrap = "https://data.iana.org/rdap/dns.json"
	defaultWhois     = "whois.iana.org"

	lookupTimeout = 15 * time.Second
	maxRDAP       = 1 << 20
	maxBootstrap  = 4 << 20
	maxWhois      = 64 << 10
)

// ErrOffline means IANA could not be reached: the request never got to the registry, so it can be retried sooner.
var ErrOffline = errors.New("no internet connection")

var (
	errNoDate   = errors.New("the registry does not report an expiry date")
	errNotFound = errors.New("the domain was not found in the registry")
)

// Client finds the registration expiry date. Zero field values mean the real IANA addresses.
type Client struct {
	HTTP         *http.Client
	BootstrapURL string
	WhoisRoot    string // the server that knows the WHOIS servers of zones
	// Dial connects to port 43 of a WHOIS server.
	Dial func(ctx context.Context, server string) (net.Conn, error)
}

// NewClient creates a client for the real registries.
func NewClient() *Client {
	return &Client{
		HTTP:         &http.Client{Timeout: lookupTimeout},
		BootstrapURL: defaultBootstrap,
		WhoisRoot:    defaultWhois,
		Dial: func(ctx context.Context, server string) (net.Conn, error) {
			d := net.Dialer{Timeout: lookupTimeout}
			return d.DialContext(ctx, "tcp", net.JoinHostPort(server, "43"))
		},
	}
}

// Bootstrap maps zones to RDAP servers.
type Bootstrap map[string]string

// Bootstrap loads the list of RDAP servers from IANA.
func (c *Client) Bootstrap(ctx context.Context) (Bootstrap, error) {
	var doc struct {
		Services [][][]string `json:"services"`
	}
	if status, err := c.getJSON(ctx, c.BootstrapURL, maxBootstrap, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrOffline, err)
	} else if status != http.StatusOK {
		return nil, fmt.Errorf("%w: RDAP server list, status %d", ErrOffline, status)
	}
	b := Bootstrap{}
	for _, s := range doc.Services {
		if len(s) < 2 {
			continue
		}
		var base string
		for _, u := range s[1] {
			if strings.HasPrefix(u, "https://") || (base == "" && strings.HasPrefix(u, "http://")) {
				base = u
			}
		}
		if base == "" {
			continue
		}
		for _, zone := range s[0] {
			b[strings.ToLower(zone)] = strings.TrimSuffix(base, "/") + "/"
		}
	}
	return b, nil
}

// getJSON parses a 200 response; for other codes it returns only the code.
func (c *Client) getJSON(ctx context.Context, addr string, limit int64, v any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/rdap+json, application/json")
	req.Header.Set("User-Agent", "Ductdash")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(v); err != nil {
		return 0, fmt.Errorf("parsing the response: %w", err)
	}
	return resp.StatusCode, nil
}

// Expires returns the registration expiry date and its source. If the zone has no RDAP
// or RDAP gave no date, it queries WHOIS.
func (c *Client) Expires(ctx context.Context, b Bootstrap, domain string) (time.Time, string, error) {
	zone := domain[strings.LastIndexByte(domain, '.')+1:]
	var rdapErr error
	if base := b[zone]; base != "" {
		t, err := c.rdap(ctx, base, domain)
		if err == nil {
			return t, SourceRDAP, nil
		}
		if errors.Is(err, errNotFound) {
			return time.Time{}, SourceRDAP, err
		}
		rdapErr = fmt.Errorf("RDAP: %w", err)
	}
	t, err := c.whois(ctx, zone, domain)
	if err != nil {
		return time.Time{}, SourceWHOIS, errors.Join(rdapErr, fmt.Errorf("WHOIS: %w", err))
	}
	return t, SourceWHOIS, nil
}

func (c *Client) rdap(ctx context.Context, base, domain string) (time.Time, error) {
	var doc struct {
		Events []struct {
			Action string `json:"eventAction"`
			Date   string `json:"eventDate"`
		} `json:"events"`
	}
	status, err := c.getJSON(ctx, base+"domain/"+url.PathEscape(domain), maxRDAP, &doc)
	switch {
	case err != nil:
		return time.Time{}, err
	case status == http.StatusNotFound:
		return time.Time{}, errNotFound
	case status != http.StatusOK:
		return time.Time{}, fmt.Errorf("status %d", status)
	}
	for _, e := range doc.Events {
		if strings.EqualFold(e.Action, "expiration") {
			if t, ok := parseDate(e.Date); ok {
				return t, nil
			}
		}
	}
	return time.Time{}, errNoDate
}

func (c *Client) whois(ctx context.Context, zone, domain string) (time.Time, error) {
	root, err := c.ask(ctx, c.WhoisRoot, zone)
	if err != nil {
		return time.Time{}, err
	}
	server := whoisServer(root)
	if server == "" {
		return time.Time{}, errors.New("the zone has no server")
	}
	text, err := c.ask(ctx, server, domain)
	if err != nil {
		return time.Time{}, err
	}
	if t, ok := parseWhois(text); ok {
		return t, nil
	}
	return time.Time{}, errNoDate
}

// ask sends a single WHOIS request and reads the response until the connection is closed.
func (c *Client) ask(ctx context.Context, server, query string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	conn, err := c.Dial(ctx, server)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	// Canceling the context also interrupts a read already in progress.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	if _, err := io.WriteString(conn, query+"\r\n"); err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(conn, maxWhois))
	if err != nil && len(b) == 0 {
		return "", err
	}
	return string(b), nil
}

// whoisFields iterates over "field: value" lines. The field name is in lower case, without dot leaders.
func whoisFields(text string, fn func(key, value string) (stop bool)) {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.Trim(key, " \t.[]"))
		if value = strings.TrimSpace(value); value != "" && fn(key, value) {
			return
		}
	}
}

// whoisServer finds the zone server in the IANA response.
func whoisServer(text string) (server string) {
	whoisFields(text, func(key, value string) bool {
		if key == "whois" || key == "refer" {
			// The name came in plain text: connect only to a public host.
			if _, ok := Registered(value); ok {
				server = strings.ToLower(value)
			}
		}
		return server != ""
	})
	return server
}

// expiryKeys are the names registries use for the expiry date.
var expiryKeys = map[string]bool{
	"registry expiry date": true, "registrar registration expiration date": true, "paid-till": true,
	"expiry date": true, "expiration date": true, "expiration time": true, "expire date": true, "expire": true,
	"expires": true, "expires on": true, "expiry": true, "exp date": true, "expiration": true, "valid until": true,
	"validity": true, "renewal date": true, "domain expires": true, "domain expiration date": true, "record expires on": true,
}

func parseWhois(text string) (out time.Time, ok bool) {
	whoisFields(text, func(key, value string) bool {
		if expiryKeys[key] {
			out, ok = parseDate(value)
		}
		return ok
	})
	return out, ok
}

var dateLayouts = []string{
	time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05-07",
	"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02", "2006.01.02 15:04:05", "2006.01.02", "2006/01/02 15:04:05", "2006/01/02",
	"2.1.2006 15:04:05", "2.1.2006", "2-Jan-2006 15:04:05", "2-Jan-2006", "2 Jan 2006", "2 January 2006", "January 2 2006",
	"Mon Jan 2 15:04:05 2006", "Mon Jan 2 2006", "20060102",
}

// parseDate parses a registry date. Without a time zone it is treated as UTC: that is enough for a term in days.
func parseDate(s string) (time.Time, bool) {
	s, _, _ = strings.Cut(s, " (")
	s = strings.TrimSuffix(strings.TrimSpace(s), " UTC")
	for _, l := range dateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
