package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
)

// Cookie с выбором пользователя.
const (
	cookieTheme = "hw_theme"
	cookieView  = "hw_view"
	prefsMaxAge = 365 * 24 * time.Hour
)

type prefsKey struct{}

// prefs — тема и вариант разметки текущего запроса.
type prefs struct {
	theme string
	view  string
	guess bool // cookie hw_view нет, вариант угадан по заголовкам
}

func prefsFrom(ctx context.Context) prefs {
	if p, ok := ctx.Value(prefsKey{}).(prefs); ok {
		return p
	}
	return prefs{theme: config.DefaultTheme, view: ViewDesktop, guess: true}
}

func validTheme(t string) bool {
	return t == config.ThemeDark || t == config.ThemeLight || t == config.ThemeAuto
}

func validView(v string) bool { return v == ViewDesktop || v == ViewMobile }

// detectView выбирает вариант разметки: cookie, затем Sec-CH-UA-Mobile, затем Mobi в User-Agent.
func detectView(r *http.Request) (view string, guess bool) {
	if c, err := r.Cookie(cookieView); err == nil && validView(c.Value) {
		return c.Value, false
	}
	if ch := r.Header.Get("Sec-CH-UA-Mobile"); ch != "" {
		if ch == "?1" {
			return ViewMobile, true
		}
		return ViewDesktop, true
	}
	if strings.Contains(r.UserAgent(), "Mobi") {
		return ViewMobile, true
	}
	return ViewDesktop, true
}

func setPrefCookie(w http.ResponseWriter, name, value string, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(prefsMaxAge / time.Second),
		HttpOnly: httpOnly,
		SameSite: http.SameSiteLaxMode,
	})
}

// withPrefs кладёт тему и вариант в контекст запроса. Параметр ?view= ставит cookie
// и перенаправляет на тот же адрес без параметра.
func withPrefs(cfg *config.Holder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if v := r.URL.Query().Get("view"); r.Method == http.MethodGet && v != "" {
				q := r.URL.Query()
				q.Del("view")
				u := url.URL{Path: r.URL.Path, RawQuery: q.Encode()}
				if validView(v) {
					// Скрипт проверки ширины тоже пишет эту cookie, поэтому без HttpOnly.
					setPrefCookie(w, cookieView, v, false)
				}
				http.Redirect(w, r, u.String(), http.StatusSeeOther)
				return
			}
			p := prefs{theme: cfg.Get().Settings.EffectiveTheme()}
			if c, err := r.Cookie(cookieTheme); err == nil && validTheme(c.Value) {
				p.theme = c.Value
			}
			p.view, p.guess = detectView(r)
			h := w.Header()
			h.Add("Vary", "Cookie, Sec-CH-UA-Mobile, HX-Request")
			h.Set("Accept-CH", "Sec-CH-UA-Mobile")
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), prefsKey{}, p)))
		})
	}
}

// handlePrefs сохраняет тему (hw_theme) и вариант разметки (hw_view) в cookie.
// Скрипт получает 204, обычная форма — перенаправление обратно на страницу.
func handlePrefs(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Неверный запрос", http.StatusBadRequest)
		return
	}
	theme, view := r.PostForm.Get("theme"), r.PostForm.Get("view")
	if (theme != "" && !validTheme(theme)) || (view != "" && !validView(view)) || (theme == "" && view == "") {
		http.Error(w, "Неверная тема или вариант", http.StatusBadRequest)
		return
	}
	if theme != "" {
		setPrefCookie(w, cookieTheme, theme, true)
	}
	if view != "" {
		setPrefCookie(w, cookieView, view, false)
	}
	if r.Header.Get("X-HW-Fetch") == "1" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, safeBack(r.PostForm.Get("back")), http.StatusSeeOther)
}

// safeBack пропускает только локальный путь, чтобы форма не уводила на чужой сайт.
func safeBack(s string) string {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\\r\n") {
		return "/"
	}
	return s
}
