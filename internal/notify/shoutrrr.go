package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/containrrr/shoutrrr/pkg/router"
	"github.com/containrrr/shoutrrr/pkg/types"

	"github.com/HoskeOwl/ductdash/internal/config"
)

const (
	// httpTimeout limits a single shoutrrr HTTP request: the library does not accept a context.
	httpTimeout = 10 * time.Second
	// maxBytes is the text limit. Telegram in shoutrrr rejects anything over 4096 bytes.
	maxBytes = 3900
)

// Shoutrrr sends messages through the shoutrrr library.
type Shoutrrr struct {
	getenv func(string) string
}

// NewShoutrrr creates a sender. It is called once at startup: shoutrrr accesses the network through
// http.DefaultClient, so the timeout is set on that client. Probes do not use it.
func NewShoutrrr() *Shoutrrr {
	http.DefaultClient.Timeout = httpTimeout
	return &Shoutrrr{getenv: os.Getenv}
}

// Send implements Notifier. A URL of the form env:NAME is read from the environment variable on every send.
func (s *Shoutrrr) Send(ctx context.Context, rawURL string, m Message) error {
	if name, ok := strings.CutPrefix(rawURL, "env:"); ok {
		if rawURL = strings.TrimSpace(s.getenv(name)); rawURL == "" {
			return fmt.Errorf("environment variable %s is not set", name)
		}
	}
	rawURL = config.ChannelURL(rawURL) // the variable or the YAML may hold a webhook address as copied
	addr, raw := rawURL, ""
	if isScheme(rawURL, config.ServiceDiscord) {
		var err error
		if addr, raw, err = discordRaw(rawURL, m); err != nil {
			return redact(rawURL, err)
		}
	}
	// We do not pass a logger: shoutrrr writes the URL with the token to it.
	svc, err := (&router.ServiceRouter{}).Locate(addr)
	if err != nil {
		return redact(rawURL, err)
	}
	text := m.Title
	if m.Text != "" {
		text += "\n" + m.Text
	}
	params := types.Params{}
	// Not every channel supports a title and silent sending, and some services respond to an unknown
	// parameter with an error. The other channels get plain text.
	switch {
	case raw != "":
		text = raw
	case isScheme(rawURL, config.ServiceSlack):
		// shoutrrr makes a separate attachment of every line of the text, but sends the title as is.
		params.SetTitle(slackText(m))
		text = ""
	case isScheme(rawURL, "telegram"):
		if m.Text != "" {
			params.SetTitle(m.Title)
			text = m.Text
		}
		if m.Silent {
			params["notification"] = "no"
		}
		text = truncate(text, maxBytes)
	default:
		text = truncate(text, maxBytes)
	}

	errc := make(chan error, 1)
	go func() { errc <- svc.Send(text, &params) }()
	select {
	case err := <-errc:
		if err != nil {
			return redact(rawURL, err)
		}
		return nil
	case <-ctx.Done():
		return errors.New("the channel did not respond in time")
	}
}

func isScheme(rawURL, want string) bool {
	scheme, _, _ := strings.Cut(rawURL, "://")
	return strings.EqualFold(scheme, want)
}

// truncate cuts the text to n bytes at a character boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const tail = "…"
	n -= len(tail)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + tail
}

// hidden replaces secrets in the error text.
const hidden = "•••"

// urlRe finds addresses in the error text: many services have the token in the request path.
var urlRe = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>]+`)

// redact removes addresses and all parts of the channel URL from an error. The original error is deliberately
// not wrapped: with %w its text, token included, could be retrieved.
func redact(rawURL string, err error) error {
	msg := urlRe.ReplaceAllString(err.Error(), hidden)
	for _, s := range secrets(rawURL) {
		msg = strings.ReplaceAll(msg, s, hidden)
	}
	return errors.New(truncate(msg, 300))
}

// secrets returns the URL parts that must not be shown, starting with the longest.
func secrets(rawURL string) []string {
	set := map[string]bool{rawURL: true}
	if _, rest, ok := strings.Cut(rawURL, "://"); ok {
		set[rest] = true
		if i := strings.LastIndex(rest, "@"); i > 0 {
			set[rest[:i]] = true
		}
	}
	if u, err := url.Parse(rawURL); err == nil {
		if u.User != nil {
			pass, _ := u.User.Password()
			set[u.User.Username()], set[pass] = true, true
			set[u.User.Username()+":"+pass] = true
		}
		for _, p := range strings.Split(u.Path, "/") {
			set[p] = true
		}
		for _, vals := range u.Query() {
			for _, v := range vals {
				set[v] = true
			}
		}
	}
	var out []string
	for s := range set {
		// Short values like "yes" occur in ordinary text and are never secrets.
		if len(s) < 5 {
			continue
		}
		out = append(out, s)
		for _, esc := range []string{url.QueryEscape(s), url.PathEscape(s)} {
			if esc != s {
				out = append(out, esc)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}
