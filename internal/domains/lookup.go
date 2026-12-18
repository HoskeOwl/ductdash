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
	// Источники даты.
	SourceRDAP  = "rdap"
	SourceWHOIS = "whois"

	defaultBootstrap = "https://data.iana.org/rdap/dns.json"
	defaultWhois     = "whois.iana.org"

	lookupTimeout = 15 * time.Second
	maxRDAP       = 1 << 20
	maxBootstrap  = 4 << 20
	maxWhois      = 64 << 10
)

// ErrOffline — не удалось связаться с IANA: до реестра запрос не дошёл, его можно повторить раньше.
var ErrOffline = errors.New("no internet connection")

var (
	errNoDate   = errors.New("the registry does not report an expiry date")
	errNotFound = errors.New("the domain was not found in the registry")
)

// Client узнаёт дату окончания регистрации. Нулевое значение полей — настоящие адреса IANA.
type Client struct {
	HTTP         *http.Client
	BootstrapURL string
	WhoisRoot    string // сервер, который знает WHOIS-серверы зон
	// Dial соединяется с портом 43 сервера WHOIS.
	Dial func(ctx context.Context, server string) (net.Conn, error)
}

// NewClient создаёт клиента для настоящих реестров.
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

// Bootstrap — серверы RDAP по зонам.
type Bootstrap map[string]string

// Bootstrap загружает список серверов RDAP у IANA.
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

// getJSON разбирает ответ 200; для других кодов возвращает только код.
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

// Expires возвращает дату окончания регистрации и её источник. Если RDAP у зоны нет
// или он не назвал дату, спрашивает WHOIS.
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

// ask отправляет один запрос WHOIS и читает ответ до закрытия соединения.
func (c *Client) ask(ctx context.Context, server, query string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	conn, err := c.Dial(ctx, server)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	// Отмена контекста прерывает и уже начатое чтение.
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

// whoisFields перебирает строки «поле: значение». Имя поля — в нижнем регистре, без отточий.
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

// whoisServer ищет сервер зоны в ответе IANA.
func whoisServer(text string) (server string) {
	whoisFields(text, func(key, value string) bool {
		if key == "whois" || key == "refer" {
			// Имя пришло открытым текстом: соединяемся только с публичным узлом.
			if _, ok := Registered(value); ok {
				server = strings.ToLower(value)
			}
		}
		return server != ""
	})
	return server
}

// expiryKeys — как реестры называют дату окончания.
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

// parseDate разбирает дату реестра. Без пояса считается UTC: для срока в днях этого хватает.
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
