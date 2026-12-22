package admin

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	cookieSession = "hw_admin"
	sessionTTL    = 30 * 24 * time.Hour
	maxSessions   = 100
	// MinPassword — наименьшая длина пароля админки.
	MinPassword = 8

	hashScheme = "pbkdf2-sha256"
	hashIter   = 600_000
	saltLen    = 16
	keyLen     = 32
)

// HashPassword считает хеш пароля: pbkdf2-sha256$итерации$соль$ключ.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, hashIter, keyLen)
	if err != nil {
		return "", fmt.Errorf("password hash: %w", err)
	}
	enc := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("%s$%d$%s$%s", hashScheme, hashIter, enc(salt), enc(key)), nil
}

// CheckPassword сравнивает пароль с хешем. Повреждённый хеш не подходит ни к какому паролю.
func CheckPassword(hash, password string) bool {
	p := strings.Split(hash, "$")
	if len(p) != 4 || p[0] != hashScheme {
		return false
	}
	iter, err := strconv.Atoi(p[1])
	salt, err1 := base64.RawStdEncoding.DecodeString(p[2])
	want, err2 := base64.RawStdEncoding.DecodeString(p[3])
	if err != nil || err1 != nil || err2 != nil || iter < 1 || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// sessions — открытые входы. Живут в памяти: после перезапуска нужно войти снова.
type sessions struct {
	now func() time.Time

	// check пропускает по одной проверке пароля: перебор не займёт все ядра.
	check sync.Mutex

	mu sync.Mutex
	m  map[[32]byte]time.Time // хеш токена → срок
}

func (s *sessions) create() string {
	token := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.m == nil {
		s.m = map[[32]byte]time.Time{}
	}
	var oldest [32]byte
	var at time.Time
	for k, exp := range s.m {
		if now.After(exp) {
			delete(s.m, k)
		} else if at.IsZero() || exp.Before(at) {
			oldest, at = k, exp
		}
	}
	if len(s.m) >= maxSessions {
		delete(s.m, oldest)
	}
	s.m[sha256.Sum256([]byte(token))] = now.Add(sessionTTL)
	return token
}

func (s *sessions) valid(r *http.Request) bool {
	c, err := r.Cookie(cookieSession)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[sha256.Sum256([]byte(c.Value))]
	return ok && s.now().Before(exp)
}

func (s *sessions) clear() {
	s.mu.Lock()
	clear(s.m)
	s.mu.Unlock()
}

func (h *Handler) startSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieSession, Value: h.sessions.create(), Path: "/admin",
		MaxAge: int(sessionTTL / time.Second), HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	})
}

// checkOrigin отклоняет POST с чужих сайтов. Браузеры всегда присылают Origin в POST,
// поэтому запрос и без Origin, и без Sec-Fetch-Site тоже не проходит.
func (h *Handler) checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
			h.Log.WarnContext(r.Context(), "cross-site request rejected", "path", r.URL.Path, "origin", r.Header.Get("Origin"))
			http.Error(w, h.loc().T("The request came from another site"), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func sameOrigin(r *http.Request) bool {
	// Sec-Fetch-Site надёжнее: он не зависит от того, меняет ли прокси заголовок Host.
	// По http его присылают не все браузеры.
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	u, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// requireLogin пропускает в админку, если пароль не задан или вход выполнен.
func (h *Handler) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.Config.Get().Settings.PasswordHash == "" || r.URL.Path == "/admin/login" || h.sessions.valid(r) {
			next.ServeHTTP(w, r)
			return
		}
		to := "/admin/login"
		if r.Method == http.MethodGet && !forDialog(r) {
			to += "?back=" + url.QueryEscape(r.URL.Path)
		}
		if isHTMX(r) {
			// Страница входа без меню: её нужно открыть целиком, а не вставить внутрь текущей.
			w.Header().Set("HX-Redirect", to)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		seeOther(w, r, to)
	})
}

// LoginView — данные страницы входа.
type LoginView struct {
	Form *Form
	Back string
}

func (h *Handler) loginPage(w http.ResponseWriter, r *http.Request) {
	back := adminBack(r.URL.Query().Get("back"))
	if h.Config.Get().Settings.PasswordHash == "" || h.sessions.valid(r) {
		seeOther(w, r, back)
		return
	}
	h.Render.Render(w, r, http.StatusOK, "admin/login", "admin", LoginView{Form: newForm(), Back: back})
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, badRequest("Invalid request"))
		return
	}
	back := adminBack(r.PostForm.Get("back"))
	h.sessions.check.Lock()
	hash := h.Config.Get().Settings.PasswordHash
	ok := hash == "" || CheckPassword(hash, r.PostForm.Get("password"))
	h.sessions.check.Unlock()
	if !ok {
		h.Log.WarnContext(r.Context(), "wrong admin password", "from", r.RemoteAddr)
		f := h.newForm()
		f.Fail("password", "password", "Wrong password. Try again.")
		h.Render.Render(w, r, http.StatusUnprocessableEntity, "admin/login", "admin", LoginView{Form: f, Back: back})
		return
	}
	if hash != "" {
		h.startSession(w, r)
	}
	seeOther(w, r, back)
}

// adminBack пропускает только путь внутри админки.
func adminBack(s string) string {
	if (s != "/admin" && !strings.HasPrefix(s, "/admin/")) || strings.HasPrefix(s, "/admin/login") || strings.ContainsAny(s, "\\\r\n") || strings.Contains(s, "..") {
		return "/admin"
	}
	return s
}
