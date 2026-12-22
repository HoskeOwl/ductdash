package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

const token = "123456789:AAExampleSecret_Token-42"

const tgURL = "telegram://" + token + "@telegram?chats=987654321"

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stub replaces the network of shoutrrr for the duration of the test.
func stub(t *testing.T, f roundTrip) *Shoutrrr {
	t.Helper()
	old := *http.DefaultClient
	t.Cleanup(func() { *http.DefaultClient = old })
	s := NewShoutrrr()
	if http.DefaultClient.Timeout == 0 {
		t.Fatal("у http.DefaultClient нет таймаута")
	}
	http.DefaultClient.Transport = f
	s.getenv = func(k string) string { return map[string]string{"TG": tgURL}[k] }
	return s
}

func reply(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Status: fmt.Sprint(code), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestTelegramPayload(t *testing.T) {
	tests := []struct {
		name    string
		m       Message
		want    []string
		notWant string
	}{
		{"со звуком", Message{Title: "nas is down", Text: "Since 12:00 <b>"},
			[]string{`\u003cb\u003enas is down\u003c/b\u003e\nSince 12:00 \u0026lt;b\u0026gt;`, `"chat_id": "987654321"`}, `"disable_notification": true`},
		{"без звука", Message{Title: "nas", Text: "x", Silent: true}, []string{`"disable_notification": true`}, "\x00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body, path string
			s := stub(t, func(r *http.Request) (*http.Response, error) {
				b, _ := io.ReadAll(r.Body)
				body, path = string(b), r.URL.Path
				return reply(200, `{"ok":true,"result":{}}`)
			})
			if err := s.Send(context.Background(), "env:TG", tt.m); err != nil {
				t.Fatal(err)
			}
			if path != "/bot"+token+"/sendMessage" {
				t.Errorf("путь %s", path)
			}
			body = strings.ReplaceAll(body, `":"`, `": "`)
			body = strings.ReplaceAll(body, `":true`, `": true`)
			for _, w := range tt.want {
				if !strings.Contains(body, w) {
					t.Errorf("нет %s в %s", w, body)
				}
			}
			if strings.Contains(body, tt.notWant) {
				t.Errorf("лишнее %s в %s", tt.notWant, body)
			}
		})
	}
}

const (
	discordHook = "https://discord.com/api/webhooks/123456789/AAExampleSecret_Token-42"
	slackHook   = "https://hooks.slack.com/services/T00000000/B00000000/AAExampleSecretToken42abcdef"
)

// Discord and Slack accept both the copied webhook address and the shoutrrr form.
func TestWebhookPayload(t *testing.T) {
	digest := Message{Kind: KindDigest, Title: "Digest", Text: "a\nb"}
	discordAddr := "discord.com/api/webhooks/123456789/AAExampleSecret_Token-42"
	slackAddr := "hooks.slack.com/services/T00000000/B00000000/AAExampleSecretToken42abcdef"
	tests := []struct {
		name, url string
		m         Message
		addr      string
		want      string
	}{
		{"discord", discordHook, Message{Kind: KindDown, Title: "my_nas is down", Text: "Cause: <@1>"}, discordAddr,
			`{"embeds":[{"title":"my\\_nas is down","description":"Cause: \\<@1>","color":15026253}]}`},
		{"discord без звука", discordHook, Message{Kind: KindUp, Title: "nas", Silent: true}, discordAddr,
			`{"flags":4096,"embeds":[{"title":"nas","color":3187820}]}`},
		{"discord с параметрами", "discord://AAExampleSecret_Token-42@123456789?thread_id=7&username=Bot&avatar=https%3A%2F%2Fe.org%2Fa.png", digest,
			discordAddr + "?thread_id=7",
			`{"username":"Bot","avatar_url":"https://e.org/a.png","embeds":[{"title":"Digest","description":"a\nb","color":8155094}]}`},
		{"slack", slackHook, Message{Kind: KindDown, Title: "nas <!channel>", Text: "a & b"}, slackAddr,
			`{"text":"🔴 *nas &lt;!channel&gt;*\na &amp; b"}`},
		{"slack, несколько строк без звука", "slack://hook:T00000000-B00000000-AAExampleSecretToken42abcdef@webhook",
			Message{Kind: KindDigest, Title: "Digest", Text: "a\nb", Silent: true}, slackAddr, `{"text":"🔵 *Digest*\na\nb"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var bodies, addrs []string
			s := stub(t, func(r *http.Request) (*http.Response, error) {
				b, _ := io.ReadAll(r.Body)
				bodies, addrs = append(bodies, string(b)), append(addrs, strings.TrimPrefix(r.URL.String(), "https://"))
				if strings.Contains(r.URL.Host, "slack") {
					return reply(200, "ok")
				}
				return reply(204, "")
			})
			s.getenv = func(string) string { return tt.url }
			for _, addr := range []string{tt.url, "env:HOOK"} {
				if err := s.Send(context.Background(), addr, tt.m); err != nil {
					t.Fatal(err)
				}
			}
			if len(bodies) != 2 || addrs[0] != tt.addr || addrs[1] != tt.addr {
				t.Fatalf("запросы %v, нужны два на %s", addrs, tt.addr)
			}
			var got, want any
			if err := json.Unmarshal([]byte(bodies[0]), &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("тело %s, нужно %s", bodies[0], tt.want)
			}
		})
	}
}

func TestDiscordLimits(t *testing.T) {
	_, body, err := discordRaw("discord://t@1", Message{Title: strings.Repeat("я", 300), Text: strings.Repeat("_", 4000)})
	if err != nil {
		t.Fatal(err)
	}
	var p discordPayload
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(p.Embeds[0].Title); n != discordTitleMax {
		t.Errorf("заголовок %d символов", n)
	}
	if n := utf8.RuneCountInString(p.Embeds[0].Description); n != discordTextMax {
		t.Errorf("текст %d символов", n)
	}
}

// TestNoTokenInErrors checks that a delivery error is always returned and never contains the token.
func TestNoTokenInErrors(t *testing.T) {
	netErr := func(*http.Request) (*http.Response, error) { return nil, errors.New("dial tcp: connection refused") }
	tests := []struct {
		name, url string
		f         roundTrip
		want      string
	}{
		{"нет сети", tgURL, netErr, "connection refused"},
		{"429", tgURL, func(*http.Request) (*http.Response, error) {
			return reply(429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 5"}`)
		}, "Too Many Requests"},
		{"токен в ответе сервера", tgURL, func(*http.Request) (*http.Response, error) {
			return reply(404, `{"ok":false,"error_code":404,"description":"no bot `+token+`"}`)
		}, "no bot"},
		{"неверный токен", "telegram://AAExampleSecret_Token-42@telegram?chats=1", netErr, "invalid telegram token"},
		{"неразбираемый URL", "telegram://" + token + "@tele gram?chats=%zz", netErr, ""},
		{"неизвестный сервис", "nosuch://" + token + "@host", netErr, "unknown service"},
		{"discord", "discord://AAExampleSecret_Token-42@123456789", netErr, ""},
		{"адрес discord", discordHook, netErr, "connection refused"},
		{"адрес slack", slackHook, netErr, "connection refused"},
		{"ответ discord", discordHook, func(*http.Request) (*http.Response, error) { return reply(404, "") }, "404"},
		{"ответ slack", slackHook, func(*http.Request) (*http.Response, error) { return reply(404, "no_service") }, "no_service"},
		{"webhook", "generic+https://example.com/AAExampleSecret_Token-42", netErr, ""},
		{"slack", "slack://hook:AAExampleSecret_Token-42@webhook", netErr, ""},
		{"нет переменной", "env:MISSING", netErr, "environment variable MISSING is not set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := stub(t, tt.f)
			err := s.Send(context.Background(), tt.url, Message{Title: "t", Text: "x"})
			if err == nil {
				t.Fatal("ошибка потеряна")
			}
			for e := err; e != nil; e = errors.Unwrap(e) {
				for _, secret := range []string{"AAExample", "Secret_Token", "123456789"} {
					if strings.Contains(e.Error(), secret) {
						t.Fatalf("в ошибке есть %s: %s", secret, e)
					}
				}
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ошибка %q, нужно %q", err, tt.want)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	long := strings.Repeat("я", 5000)
	got := truncate(long, maxBytes)
	if len(got) > maxBytes || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Errorf("длина %d, верный UTF-8 %v", len(got), utf8.ValidString(got))
	}
	if truncate("коротко", 100) != "коротко" {
		t.Error("короткий текст изменён")
	}
}
