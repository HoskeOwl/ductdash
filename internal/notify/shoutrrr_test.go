package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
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
