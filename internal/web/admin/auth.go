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
	cookieSession = "hw_session"
	sessionTTL    = 30 * 24 * time.Hour
	maxSessions   = 100
	// MinPassword is the minimum length of a password.
	MinPassword = 8

	hashScheme = "pbkdf2-sha256"
	saltLen    = 16
	keyLen     = 32
)

// HashIter is the number of pbkdf2 iterations for new hashes. Only tests change it.
var HashIter = 600_000

// HashPassword computes a password hash: pbkdf2-sha256$iterations$salt$key.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, HashIter, keyLen)
	if err != nil {
		return "", fmt.Errorf("password hash: %w", err)
	}
	enc := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("%s$%d$%s$%s", hashScheme, HashIter, enc(salt), enc(key)), nil
}

// CheckPassword compares a password with a hash. A corrupted hash matches no password.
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

// sessions are the active logins. They live in memory: after a restart you have to log in again.
type sessions struct {
	now func() time.Time

	mu sync.Mutex
	m  map[[32]byte]time.Time // token hash → expiry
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

// startSession logs the browser in. There is one cookie for both kinds of login: signing in as the admin
// replaces the login for viewing.
func startSession(w http.ResponseWriter, r *http.Request, s *sessions) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieSession, Value: s.create(), Path: "/",
		MaxAge: int(sessionTTL / time.Second), HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	})
}

// checkOrigin rejects POST requests from other sites. Browsers always send Origin with POST,
// so a request with neither Origin nor Sec-Fetch-Site is rejected too.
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
	// Sec-Fetch-Site is more reliable: it does not depend on whether a proxy changes the Host header.
	// Not all browsers send it over http.
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	u, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// isAdmin reports that the request may change everything: it is logged in as the admin or there is no admin password.
func (h *Handler) isAdmin(r *http.Request) bool {
	return h.Config.Get().Settings.PasswordHash == "" || h.admins.valid(r)
}

// CanView reports that the request may open the home page and monitoring.
func (h *Handler) CanView(r *http.Request) bool {
	return h.Config.Get().Settings.ViewPasswordHash == "" || h.isAdmin(r) || h.viewers.valid(r)
}

// ReadOnly reports that the pages are shown without the links and buttons of the admin panel. Without a viewing
// password they stay visible to everyone and lead to the sign-in page. The restriction itself is requireLogin.
func (h *Handler) ReadOnly(r *http.Request) bool {
	return h.Config.Get().Settings.ViewPasswordHash != "" && !h.isAdmin(r)
}

// requireLogin lets a request into the admin panel if no password is set or the user is logged in.
func (h *Handler) requireLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/login" || h.isAdmin(r) {
			next.ServeHTTP(w, r)
			return
		}
		toLogin(w, r, "/admin/login", r.URL.Path)
	})
}

// RequireView lets a request to a page through if viewing is open or the user is logged in.
func (h *Handler) RequireView(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.CanView(r) {
			next.ServeHTTP(w, r)
			return
		}
		toLogin(w, r, "/login", r.URL.RequestURI())
	})
}

// RequireViewData is RequireView for everything that is not a page: without a login it responds with 401.
func (h *Handler) RequireViewData(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.CanView(r) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Sign-in required", http.StatusUnauthorized)
	})
}

// toLogin sends the browser to a sign-in page, from which it returns to back.
func toLogin(w http.ResponseWriter, r *http.Request, to, back string) {
	if r.Method == http.MethodGet && !forDialog(r) {
		to += "?back=" + url.QueryEscape(back)
	}
	w.Header().Set("Cache-Control", "no-store")
	if isHTMX(r) {
		// The login page has no menu: it must be opened as a whole, not inserted into the current one.
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	seeOther(w, r, to)
}

// LoginView is the data of both sign-in pages.
type LoginView struct {
	Form   *Form
	Back   string
	Action string
	View   bool // sign-in for viewing, not for the admin panel
	Open   bool // the home page is open without a password
}

func (h *Handler) renderLogin(w http.ResponseWriter, r *http.Request, status int, v LoginView) {
	active := "admin"
	v.Action = "/admin/login"
	if v.View {
		active, v.Action = "", "/login"
	}
	v.Open = h.Config.Get().Settings.ViewPasswordHash == ""
	h.Render.Render(w, r, status, "admin/login", active, v)
}

func (h *Handler) loginPage(w http.ResponseWriter, r *http.Request) {
	back := adminBack(r.URL.Query().Get("back"))
	if h.isAdmin(r) {
		seeOther(w, r, back)
		return
	}
	h.renderLogin(w, r, http.StatusOK, LoginView{Form: newForm(), Back: back})
}

func (h *Handler) viewLoginPage(w http.ResponseWriter, r *http.Request) {
	back := viewBack(r.URL.Query().Get("back"))
	if h.CanView(r) {
		seeOther(w, r, back)
		return
	}
	h.renderLogin(w, r, http.StatusOK, LoginView{Form: newForm(), Back: back, View: true})
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request)     { h.signIn(w, r, false) }
func (h *Handler) viewLogin(w http.ResponseWriter, r *http.Request) { h.signIn(w, r, true) }

// signIn checks the password from a sign-in page. The one for viewing accepts both passwords,
// the one of the admin panel only the admin password.
func (h *Handler) signIn(w http.ResponseWriter, r *http.Request, view bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, badRequest("Invalid request"))
		return
	}
	back := adminBack(r.PostForm.Get("back"))
	if view {
		back = viewBack(r.PostForm.Get("back"))
	}
	as, ok := h.checkLogin(r.PostForm.Get("password"), view)
	if !ok {
		h.Log.WarnContext(r.Context(), "wrong password", "path", r.URL.Path, "from", r.RemoteAddr)
		f := h.newForm()
		f.Fail("password", "password", "Wrong password. Try again.")
		h.renderLogin(w, r, http.StatusUnprocessableEntity, LoginView{Form: f, Back: back, View: view})
		return
	}
	if as != nil {
		startSession(w, r, as)
	}
	seeOther(w, r, back)
}

// checkLogin finds what the password opens. No sessions with ok means that no login is needed.
func (h *Handler) checkLogin(password string, view bool) (as *sessions, ok bool) {
	h.passwords.Lock()
	defer h.passwords.Unlock()
	s := h.Config.Get().Settings
	switch {
	case s.PasswordHash == "" || view && s.ViewPasswordHash == "":
		return nil, true
	case view && CheckPassword(s.ViewPasswordHash, password):
		return &h.viewers, true
	case CheckPassword(s.PasswordHash, password):
		return &h.admins, true
	}
	return nil, false
}

// adminBack accepts only a path inside the admin panel.
func adminBack(s string) string {
	if (s != "/admin" && !strings.HasPrefix(s, "/admin/")) || strings.HasPrefix(s, "/admin/login") || strings.Contains(s, "..") || LocalPath(s) != s {
		return "/admin"
	}
	return s
}

// viewBack accepts only a local path other than the sign-in page itself.
func viewBack(s string) string {
	if s == "/login" || strings.HasPrefix(s, "/login?") {
		return "/"
	}
	return LocalPath(s)
}

// LocalPath returns s if it is a path on this site, otherwise the home page. Browsers drop control characters
// from addresses and read a backslash as a slash, so both could turn a path into another site.
func LocalPath(s string) string {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == '\\' }) {
		return "/"
	}
	return s
}
