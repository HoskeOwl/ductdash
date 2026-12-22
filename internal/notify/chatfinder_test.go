package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "123456:SECRET_token-abc"

// fakeBot responds like the Bot API.
type fakeBot struct {
	updates []string
	status  int
	desc    string
	queries []string
}

func (b *fakeBot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/bot"+testToken+"/") {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/getMe") {
		_, _ = io.WriteString(w, `{"ok":true,"result":{"username":"home_bot"}}`)
		return
	}
	b.queries = append(b.queries, r.URL.RawQuery)
	if b.status != 0 {
		w.WriteHeader(b.status)
		_, _ = fmt.Fprintf(w, `{"ok":false,"description":%q}`, b.desc)
		return
	}
	_, _ = io.WriteString(w, `{"ok":true,"result":[`+strings.Join(b.updates, ",")+`]}`)
}

func msg(id int, chat string) string {
	return fmt.Sprintf(`{"update_id":%d,"message":{"chat":%s}}`, id, chat)
}

func TestChatFinder(t *testing.T) {
	bot := &fakeBot{updates: []string{
		msg(10, `{"id":42,"type":"private","first_name":"Анна","last_name":"К","username":"anna"}`),
	}}
	srv := httptest.NewServer(bot)
	defer srv.Close()
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	f := newChatFinder(srv.URL, func() time.Time { return now })
	ctx := context.Background()

	if _, err := f.Start(ctx, "1:wrong"); !errors.Is(err, ErrBotToken) {
		t.Errorf("чужой токен: %v", err)
	}
	l, err := f.Start(ctx, testToken)
	if err != nil || l.Bot != "home_bot" || len(l.Chats) != 1 {
		t.Fatalf("первый запрос: %+v, %v", l, err)
	}
	if c := l.Chats[0]; c != (Chat{ID: 42, Title: "Анна К", Username: "anna", Type: "private", Messages: 0}) {
		t.Errorf("чат %+v", c)
	}

	group := `{"id":-1001,"type":"supergroup","title":"Дом"}`
	nameless := `{"id":7,"type":"private"}`
	steps := []struct {
		name  string
		add   []string
		after time.Duration
		want  string // id:messages
		bump  bool   // the version has grown
	}{
		{"рано: к Telegram не ходим", []string{msg(11, group)}, 500 * time.Millisecond, "42:0", false},
		{"новая группа", nil, time.Second, "42:0 -1001:1", true},
		{"те же обновления второй раз не считаются", nil, time.Second, "42:0 -1001:1", false},
		{"ещё сообщения и чат без имени", []string{msg(12, group), msg(13, nameless), msg(14, group)}, time.Second, "42:0 -1001:3 7:1", true},
		{"бота добавили в канал, потом пост", []string{
			`{"update_id":15,"my_chat_member":{"chat":{"id":-5,"type":"channel","title":"К"},"new_chat_member":{"status":"administrator"}}}`,
			`{"update_id":16,"my_chat_member":{"chat":{"id":-6,"type":"group","title":"Ушёл"},"new_chat_member":{"status":"left"}}}`,
			`{"update_id":17,"edited_message":{"chat":{"id":42}}}`,
		}, time.Second, "42:0 -1001:3 7:1 -5:0", true},
		{"пост в канале", []string{`{"update_id":18,"channel_post":{"chat":{"id":-5,"type":"channel","title":"К"}}}`}, time.Second, "42:0 -1001:3 7:1 -5:1", true},
	}
	for _, st := range steps {
		bot.updates = append(bot.updates, st.add...)
		now = now.Add(st.after)
		prev := l.Version
		var ok bool
		if l, ok = f.Poll(ctx, l.ID); !ok {
			t.Fatalf("%s: поиск пропал", st.name)
		}
		var got []string
		for _, c := range l.Chats {
			got = append(got, fmt.Sprintf("%d:%d", c.ID, c.Messages))
		}
		if s := strings.Join(got, " "); s != st.want || (l.Version > prev) != st.bump {
			t.Errorf("%s: %s, версия %d→%d; ожидалось %s", st.name, s, prev, l.Version, st.want)
		}
	}
	for _, q := range bot.queries {
		if strings.Contains(q, "offset") || strings.Contains(q, "allowed_updates") {
			t.Errorf("запрос меняет состояние бота: %s", q)
		}
	}

	// The error is visible and disappears after recovery.
	for _, tt := range []struct {
		status int
		desc   string
		want   error
	}{
		{409, "Conflict: can't use getUpdates method while webhook is active", ErrBotWebhook},
		{409, "Conflict: terminated by other getUpdates request", ErrBotBusy},
		{401, "Unauthorized", ErrBotToken},
		{500, "x", ErrBotNetwork},
		{0, "", nil},
	} {
		bot.status, bot.desc = tt.status, tt.desc
		now = now.Add(time.Second)
		prev := l.Version
		l, _ = f.Poll(ctx, l.ID)
		if !errors.Is(l.Err, tt.want) || l.Version == prev || len(l.Chats) != 4 {
			t.Errorf("%d %s: %v, чатов %d", tt.status, tt.desc, l.Err, len(l.Chats))
		}
	}

	// A full batch is confirmed, otherwise the next messages cannot be received.
	bot.updates = nil
	for i := range finderBatch {
		bot.updates = append(bot.updates, msg(100+i, group))
	}
	now = now.Add(time.Second)
	_, _ = f.Poll(ctx, l.ID)
	now = now.Add(time.Second)
	_, _ = f.Poll(ctx, l.ID)
	if q := bot.queries[len(bot.queries)-1]; !strings.HasSuffix(q, "offset=200") {
		t.Errorf("после полной порции запрос %s", q)
	}

	now = now.Add(finderTTL + time.Second)
	if _, ok := f.Poll(ctx, l.ID); ok {
		t.Error("поиск живёт дольше срока")
	}
}

func TestChatFinderHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	f := newChatFinder(url, time.Now)
	for _, tok := range []string{testToken, "bad\ntoken"} {
		if _, err := f.Start(context.Background(), tok); err == nil || strings.Contains(err.Error(), tok) {
			t.Errorf("ошибка %v", err)
		}
	}
	// Old searches are evicted, memory does not grow.
	live := httptest.NewServer(&fakeBot{})
	defer live.Close()
	f = newChatFinder(live.URL, time.Now)
	for range finderMax + 3 {
		if _, err := f.Start(context.Background(), testToken); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.searches) != finderMax {
		t.Errorf("открыто поисков: %d", len(f.searches))
	}
}

// TestChatFinderBacklog checks that the backlog from before the search is not counted, even if it came in several batches.
func TestChatFinderBacklog(t *testing.T) {
	const chat = `{"id":42,"type":"private"}`
	bot := &fakeBot{}
	for i := range finderBatch {
		bot.updates = append(bot.updates, msg(1+i, chat))
	}
	srv := httptest.NewServer(bot)
	defer srv.Close()
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	f := newChatFinder(srv.URL, func() time.Time { return now })
	l, err := f.Start(context.Background(), testToken)
	if err != nil {
		t.Fatal(err)
	}
	for i, st := range []struct {
		updates []string
		want    int
	}{
		{[]string{msg(101, chat)}, 0},
		{[]string{msg(101, chat), msg(102, chat)}, 1},
	} {
		bot.updates = st.updates
		now = now.Add(time.Second)
		l, _ = f.Poll(context.Background(), l.ID)
		if len(l.Chats) != 1 || l.Chats[0].Messages != st.want {
			t.Errorf("шаг %d: %+v, ожидалось сообщений %d", i, l.Chats, st.want)
		}
	}
}
