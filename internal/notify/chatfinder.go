package notify

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	telegramAPI = "https://api.telegram.org"
	// finderTTL is how long a search lives. We do not keep the token in memory any longer.
	finderTTL = 30 * time.Minute
	// finderMax is how many searches are open at the same time; the oldest one is evicted.
	finderMax = 8
	// finderGap allows at most one request to Telegram per this period, no matter how many tabs ask.
	finderGap = 900 * time.Millisecond
	// finderBatch is the Telegram limit for a single getUpdates response.
	finderBatch = 100
)

// FinderError is a chat search error that can be shown: it contains no token.
type FinderError string

func (e FinderError) Error() string { return string(e) }

// Chat search errors.
const (
	ErrBotToken   = FinderError("Telegram rejected the token. Check it in @BotFather")
	ErrBotWebhook = FinderError("The bot has a webhook, so its messages cannot be listed. Disable the webhook or enter the chat ID manually")
	ErrBotBusy    = FinderError("Another program is already reading this bot's messages. Stop it while you search")
	ErrBotNetwork = FinderError("Telegram is not responding. Check the server's internet connection, the request will be retried automatically")
)

// Chat is a chat where the bot has seen messages.
type Chat struct {
	ID       int64
	Title    string // empty if Telegram did not send a title
	Username string
	Type     string // private, group, supergroup, channel
	Messages int    // how many messages arrived after the search started
}

// ChatList is the search state. Version grows when something visible to the user changes.
type ChatList struct {
	ID      string
	Bot     string // bot @name without the at sign
	Chats   []Chat
	Version int
	Err     error
}

// ChatFinder finds chat ids by a bot token: it reads getUpdates and counts messages.
//
// Received updates are not confirmed (offset is not passed), so the search does not take
// messages away from other programs, and a reopened one immediately sees the chats of the last day.
// Messages that arrived before the search started reveal the chat but are not counted.
// The exception is a full batch of 100 updates: without a confirmation Telegram will not return the next ones.
type ChatFinder struct {
	base   string
	client *http.Client
	now    func() time.Time

	mu       sync.Mutex
	searches map[string]*search
}

type search struct {
	token   string
	created time.Time

	mu     sync.Mutex
	busy   bool // a request to Telegram is already in progress
	list   ChatList
	nextAt time.Time // we do not contact Telegram before this time
	offset int64
	lastID int64
	ready  bool // the backlog from before the search has been read, from now on we count messages
}

// NewChatFinder creates a chat search.
func NewChatFinder(now func() time.Time) *ChatFinder {
	return newChatFinder(telegramAPI, now)
}

func newChatFinder(base string, now func() time.Time) *ChatFinder {
	return &ChatFinder{base: base, client: &http.Client{Timeout: 10 * time.Second}, now: now, searches: map[string]*search{}}
}

// Start checks the token, opens a search and makes the first request for messages.
func (f *ChatFinder) Start(ctx context.Context, token string) (ChatList, error) {
	var me struct {
		Username string `json:"username"`
	}
	if _, err := f.call(ctx, token, "getMe", &me); err != nil {
		return ChatList{}, err
	}
	s := &search{token: token, created: f.now(), list: ChatList{ID: rand.Text(), Bot: me.Username, Version: 1}}
	f.mu.Lock()
	f.expire()
	for len(f.searches) >= finderMax {
		oldest := ""
		for id, x := range f.searches {
			if oldest == "" || x.created.Before(f.searches[oldest].created) {
				oldest = id
			}
		}
		delete(f.searches, oldest)
	}
	f.searches[s.list.ID] = s
	f.mu.Unlock()
	return f.poll(ctx, s), nil
}

// Poll requests new messages and returns the list of chats. false means the search has ended.
func (f *ChatFinder) Poll(ctx context.Context, id string) (ChatList, bool) {
	f.mu.Lock()
	f.expire()
	s := f.searches[id]
	f.mu.Unlock()
	if s == nil {
		return ChatList{}, false
	}
	return f.poll(ctx, s), true
}

// expire deletes old searches. It is called with mu held.
func (f *ChatFinder) expire() {
	for id, s := range f.searches {
		if f.now().Sub(s.created) > finderTTL {
			delete(f.searches, id)
		}
	}
}

type update struct {
	ID          int64    `json:"update_id"`
	Message     *message `json:"message"`
	ChannelPost *message `json:"channel_post"`
	// The bot was added to a chat: the chat is visible even before the first message.
	Member *struct {
		Chat chat `json:"chat"`
		New  struct {
			Status string `json:"status"`
		} `json:"new_chat_member"`
	} `json:"my_chat_member"`
}

type message struct {
	Chat chat `json:"chat"`
}

type chat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

func (f *ChatFinder) poll(ctx context.Context, s *search) ChatList {
	s.mu.Lock()
	if s.busy || f.now().Before(s.nextAt) {
		defer s.mu.Unlock()
		return s.snapshot()
	}
	s.busy = true
	method := "getUpdates?timeout=0&limit=" + strconv.Itoa(finderBatch)
	if s.offset > 0 {
		method += "&offset=" + strconv.FormatInt(s.offset, 10)
	}
	s.mu.Unlock()

	// We do not pass allowed_updates: Telegram remembers it, and that would change the bot's settings.
	var updates []update
	retry, err := f.call(ctx, s.token, method, &updates)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy = false
	s.nextAt = f.now().Add(max(finderGap, retry))
	if ctx.Err() != nil {
		return s.snapshot() // the dialog was closed in the middle of the request
	}
	if !errors.Is(err, s.list.Err) {
		s.list.Version++
	}
	s.list.Err = err
	if err != nil {
		return s.snapshot()
	}
	count := 0
	if s.ready {
		count = 1
	}
	changed := false
	for _, u := range updates {
		if u.ID <= s.lastID {
			continue
		}
		s.lastID = u.ID
		switch {
		case u.Message != nil:
			s.add(u.Message.Chat, count)
		case u.ChannelPost != nil:
			s.add(u.ChannelPost.Chat, count)
		case u.Member != nil && u.Member.New.Status != "left" && u.Member.New.Status != "kicked":
			s.add(u.Member.Chat, 0)
		default:
			continue
		}
		changed = true
	}
	if changed {
		s.list.Version++
	}
	if len(updates) >= finderBatch {
		s.offset = s.lastID + 1
	} else {
		s.ready = true
	}
	return s.snapshot()
}

// add takes a message into account. The order of chats does not change, so that rows do not jump under the cursor.
func (s *search) add(c chat, messages int) {
	title := c.Title
	if title == "" {
		title = strings.TrimSpace(c.FirstName + " " + c.LastName)
	}
	i := slices.IndexFunc(s.list.Chats, func(x Chat) bool { return x.ID == c.ID })
	if i < 0 {
		i = len(s.list.Chats)
		s.list.Chats = append(s.list.Chats, Chat{ID: c.ID})
	}
	x := &s.list.Chats[i]
	x.Title, x.Username, x.Type = title, c.Username, c.Type
	x.Messages += messages
}

func (s *search) snapshot() ChatList {
	l := s.list
	l.Chats = slices.Clone(l.Chats)
	return l
}

// call performs a Bot API request. The token is in the address, and the address gets into net/http errors,
// so the original error is not passed on.
func (f *ChatFinder) call(ctx context.Context, token, method string, result any) (retry time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.base+"/bot"+token+"/"+method, nil)
	if err != nil {
		return 0, ErrBotToken
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, ErrBotNetwork
	}
	defer resp.Body.Close()
	var body struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return 0, ErrBotNetwork
	}
	if !body.OK {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusNotFound:
			return 0, ErrBotToken
		case http.StatusConflict:
			if strings.Contains(strings.ToLower(body.Description), "webhook") {
				return 0, ErrBotWebhook
			}
			return 0, ErrBotBusy
		}
		return time.Duration(body.Parameters.RetryAfter) * time.Second, ErrBotNetwork
	}
	if err := json.Unmarshal(body.Result, result); err != nil {
		return 0, ErrBotNetwork
	}
	return 0, nil
}
