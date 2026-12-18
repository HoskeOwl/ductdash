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
)

const (
	// httpTimeout ограничивает один HTTP-запрос shoutrrr: библиотека не принимает контекст.
	httpTimeout = 10 * time.Second
	// maxBytes — предел текста. Telegram в shoutrrr отклоняет больше 4096 байт.
	maxBytes = 3900
)

// Shoutrrr отправляет сообщения через библиотеку shoutrrr.
type Shoutrrr struct {
	getenv func(string) string
}

// NewShoutrrr создаёт отправителя. Вызывается один раз при старте: shoutrrr ходит в сеть через
// http.DefaultClient, поэтому таймаут задаётся ему. Пробы этот клиент не используют.
func NewShoutrrr() *Shoutrrr {
	http.DefaultClient.Timeout = httpTimeout
	return &Shoutrrr{getenv: os.Getenv}
}

// Send реализует Notifier. URL вида env:ИМЯ берётся из переменной окружения при каждой отправке.
func (s *Shoutrrr) Send(ctx context.Context, rawURL string, m Message) error {
	if name, ok := strings.CutPrefix(rawURL, "env:"); ok {
		if rawURL = strings.TrimSpace(s.getenv(name)); rawURL == "" {
			return fmt.Errorf("environment variable %s is not set", name)
		}
	}
	// Логгер не передаём: shoutrrr пишет в него URL вместе с токеном.
	svc, err := (&router.ServiceRouter{}).Locate(rawURL)
	if err != nil {
		return redact(rawURL, err)
	}
	text := m.Title
	if m.Text != "" {
		text += "\n" + m.Text
	}
	params := types.Params{}
	// Заголовок и отправка без звука есть не у всех каналов, а на незнакомый параметр
	// часть сервисов отвечает ошибкой. Остальные каналы получают обычный текст.
	if isTelegram(rawURL) {
		if m.Text != "" {
			params.SetTitle(m.Title)
			text = m.Text
		}
		if m.Silent {
			params["notification"] = "no"
		}
	}
	text = truncate(text, maxBytes)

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

func isTelegram(rawURL string) bool {
	scheme, _, _ := strings.Cut(rawURL, "://")
	return strings.EqualFold(scheme, "telegram")
}

// truncate обрезает текст до n байт по границе символа.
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

// hidden заменяет секреты в тексте ошибки.
const hidden = "•••"

// urlRe находит адреса в тексте ошибки: у многих сервисов токен стоит в пути запроса.
var urlRe = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>]+`)

// redact убирает из ошибки адреса и все части URL канала. Исходная ошибка намеренно
// не оборачивается: через %w её текст с токеном можно было бы достать.
func redact(rawURL string, err error) error {
	msg := urlRe.ReplaceAllString(err.Error(), hidden)
	for _, s := range secrets(rawURL) {
		msg = strings.ReplaceAll(msg, s, hidden)
	}
	return errors.New(truncate(msg, 300))
}

// secrets возвращает части URL, которые нельзя показывать, начиная с самых длинных.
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
		// Короткие значения вроде «yes» встречаются в обычном тексте и секретом не бывают.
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
