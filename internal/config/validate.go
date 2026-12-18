package config

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/probe"
)

// FieldError — ошибка одного поля настроек.
type FieldError struct {
	Path string // например: dashboard.sections[Медиа].cards[Jellyfin].url
	Msg  string
}

// ValidationError собирает все ошибки снапшота, а не только первую.
type ValidationError []FieldError

func (e ValidationError) Error() string {
	parts := make([]string, len(e))
	for i, fe := range e {
		parts[i] = fe.Path + ": " + fe.Msg
	}
	return "ошибки в настройках: " + strings.Join(parts, "; ")
}

// События групп нотификаций.
var Events = []string{"down", "up", "degraded", "cert", "domain"}

var (
	colorRe   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	clockRe   = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Пределы интервала пробы.
const (
	MinIntervalS = 1
	MaxIntervalS = 24 * 60 * 60
)

// Пределы сроков хранения в днях.
const (
	MaxRawDays  = 3 * 365
	MinLongDays = 7
	MaxLongDays = 5 * 365
)

// Validate проверяет снапшот целиком и возвращает ValidationError или nil.
func Validate(s *Snapshot) error {
	var errs ValidationError
	add := func(path, format string, args ...any) {
		errs = append(errs, FieldError{Path: path, Msg: fmt.Sprintf(format, args...)})
	}

	st := s.Settings
	if len([]rune(st.Title)) > 100 {
		add("dashboard.title", "не длиннее 100 символов")
	}
	if st.Theme != "" && st.Theme != ThemeDark && st.Theme != ThemeLight && st.Theme != ThemeAuto {
		add("dashboard.theme", "допустимо dark, light или auto")
	}
	if st.Timezone != "" {
		if _, err := time.LoadLocation(st.Timezone); err != nil {
			add("dashboard.timezone", "неизвестный часовой пояс %q", st.Timezone)
		}
	}
	if st.DefaultIntervalS != 0 && (st.DefaultIntervalS < MinIntervalS || st.DefaultIntervalS > MaxIntervalS) {
		add("default_interval", "от 1 с до 24 ч")
	}
	if d := st.RawDays(); d < 1 || d > MaxRawDays {
		add("retention_raw", "от 1 до %d дней", MaxRawDays)
	}
	if d := st.HourlyDays(); d < MinLongDays || d > MaxLongDays {
		add("retention_hourly", "от %d до %d дней", MinLongDays, MaxLongDays)
	} else if d < st.RawDays() {
		add("retention_hourly", "не меньше срока всех проверок")
	}
	if d := st.IncidentsDays(); d < MinLongDays || d > MaxLongDays {
		add("retention_incidents", "от %d до %d дней", MinLongDays, MaxLongDays)
	}
	if d := st.DomainWarn(); d < 1 || d > 365 {
		add("domain_warn", "от 1 до 365 дней")
	}

	secNames := map[string]bool{}
	for _, sec := range s.Sections {
		p := fmt.Sprintf("dashboard.sections[%s]", sec.Name)
		if strings.TrimSpace(sec.Name) == "" {
			add(p+".name", "обязательное поле")
		} else if secNames[sec.Name] {
			add(p+".name", "раздел с таким названием уже есть")
		}
		secNames[sec.Name] = true
		cardNames := map[string]bool{}
		for _, c := range sec.Cards {
			cp := fmt.Sprintf("%s.cards[%s]", p, c.Name)
			if strings.TrimSpace(c.Name) == "" {
				add(cp+".name", "обязательное поле")
			} else if cardNames[c.Name] {
				add(cp+".name", "карточка с таким названием в разделе уже есть")
			}
			cardNames[c.Name] = true
			if !validLink(c.URL) {
				add(cp+".url", "нужна ссылка вида https://…")
			}
			if c.Color != "" && !colorRe.MatchString(c.Color) {
				add(cp+".color", "цвет в формате #rrggbb")
			}
			if !icons.Valid(c.Icon) {
				add(cp+".icon", "иконка builtin:<имя> или card-<id>.svg|png|webp|ico")
			}
		}
	}

	groupNames := map[string]bool{}
	for _, g := range s.Groups {
		groupNames[g.Name] = true
	}
	chanNames := map[string]bool{}
	for _, c := range s.Channels {
		p := fmt.Sprintf("notifications.channels[%s]", c.Name)
		if strings.TrimSpace(c.Name) == "" {
			add(p+".name", "обязательное поле")
		} else if chanNames[c.Name] {
			add(p+".name", "канал с таким названием уже есть")
		}
		chanNames[c.Name] = true
		if msg := checkChannelURL(c.URL); msg != "" {
			add(p+".url", "%s", msg)
		}
	}
	seenGroups := map[string]bool{}
	for _, g := range s.Groups {
		p := fmt.Sprintf("notifications.groups[%s]", g.Name)
		if strings.TrimSpace(g.Name) == "" {
			add(p+".name", "обязательное поле")
		} else if seenGroups[g.Name] {
			add(p+".name", "группа с таким названием уже есть")
		}
		seenGroups[g.Name] = true
		for _, ch := range g.Channels {
			if !chanNames[ch] {
				add(p+".channels", "нет канала %q", ch)
			}
		}
		if len(g.Events) == 0 {
			add(p+".events", "выберите хотя бы одно событие")
		}
		for _, ev := range g.Events {
			if !slices.Contains(Events, ev) {
				add(p+".events", "неизвестное событие %q", ev)
			}
		}
		if g.QuietFrom != "" || g.QuietTo != "" || g.QuietMode != "" {
			if !clockRe.MatchString(g.QuietFrom) || !clockRe.MatchString(g.QuietTo) {
				add(p+".quiet_hours", "время в формате ЧЧ:ММ")
			}
			if g.QuietMode != "silent" && g.QuietMode != "defer" {
				add(p+".quiet_hours.mode", "допустимо silent или defer")
			}
		}
		if g.RemindEvery < 0 {
			add(p+".remind_every", "не может быть отрицательным")
		}
	}

	defInterval := st.DefaultIntervalS
	if defInterval == 0 {
		defInterval = DefaultIntervalS
	}
	probeNames := map[string]bool{}
	for _, pr := range s.Probes {
		p := fmt.Sprintf("probes[%s]", pr.Name)
		if strings.TrimSpace(pr.Name) == "" {
			add(p+".name", "обязательное поле")
		} else if probeNames[pr.Name] {
			add(p+".name", "проба с таким названием уже есть")
		}
		probeNames[pr.Name] = true
		switch pr.Type {
		case ProbeHTTP:
			if !validLink(pr.Target) {
				add(p+".target", "нужен адрес вида https://…")
			}
			if pr.HTTP == nil {
				add(p, "нет настроек HTTP")
			} else {
				if pr.HTTP.MaxRedirects != nil && *pr.HTTP.MaxRedirects < 0 {
					add(p+".max_redirects", "не может быть отрицательным")
				}
				if pr.HTTP.SuccessCodes != "" {
					if _, err := probe.ParseHTTPCodes(pr.HTTP.SuccessCodes); err != nil {
						add(p+".success_codes", "%s", err.Error())
					}
				}
				if pr.HTTP.DegradedMS < 0 {
					add(p+".degraded_after", "не может быть отрицательным")
				}
			}
		case ProbeGRPC:
			if !validHostPort(pr.Target) {
				add(p+".target", "нужен адрес вида host:port")
			}
			if pr.GRPC == nil {
				add(p, "нет настроек gRPC")
			} else {
				if len(pr.GRPC.SuccessCodes) > 0 {
					if _, err := probe.ParseGRPCCodes(pr.GRPC.SuccessCodes); err != nil {
						add(p+".success_codes", "%s", err.Error())
					}
				}
				if pr.GRPC.DegradedMS < 0 {
					add(p+".degraded_after", "не может быть отрицательным")
				}
			}
		default:
			add(p+".type", "допустимо http или grpc")
		}
		interval := pr.IntervalS
		if interval == 0 {
			interval = defInterval
		} else if interval < MinIntervalS || interval > MaxIntervalS {
			add(p+".interval", "от 1 с до 24 ч")
		}
		if pr.TimeoutMS <= 0 {
			add(p+".timeout", "должен быть больше нуля")
		} else if pr.TimeoutMS > interval*1000 {
			add(p+".timeout", "не больше интервала")
		}
		if pr.FailThreshold < 1 {
			add(p+".fail_threshold", "не меньше 1")
		}
		if pr.OKThreshold < 1 {
			add(p+".ok_threshold", "не меньше 1")
		}
		for _, g := range pr.Notify {
			if !groupNames[g] {
				add(p+".notify", "нет группы %q", g)
			}
		}
	}

	if len(errs) == 0 {
		return nil
	}
	return errs
}

// ValidColor проверяет цвет плитки вида #rrggbb.
func ValidColor(s string) bool { return colorRe.MatchString(s) }

func validHostPort(s string) bool {
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" || strings.ContainsAny(host, "/?#@") {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n < 65536
}

func validLink(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// checkChannelURL проверяет URL канала. Сообщение не содержит сам URL: в нём токен.
func checkChannelURL(s string) string {
	if name, ok := strings.CutPrefix(s, "env:"); ok {
		if !envNameRe.MatchString(name) {
			return "после env: нужно имя переменной окружения"
		}
		return ""
	}
	if IsMasked(s) {
		return "URL скрыт при экспорте: укажите его заново или используйте env:ИМЯ"
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "нужен URL вида telegram://TOKEN@telegram?chats=… или env:ИМЯ"
	}
	return ""
}

// HiddenSecret заменяет в экспорте всё, что идёт после схемы в URL канала.
const HiddenSecret = "hidden-secret"

// MaskURL прячет токен канала. env:ИМЯ секрета не содержит и остаётся как есть.
func MaskURL(s string) string {
	if strings.HasPrefix(s, "env:") {
		return s
	}
	scheme, _, ok := strings.Cut(s, "://")
	if !ok {
		return HiddenSecret
	}
	return scheme + "://" + HiddenSecret
}

// DisplayURL — адрес канала для админки. У Telegram видны только id чатов,
// у остальных каналов секрет может стоять где угодно, поэтому видна только схема.
func DisplayURL(s string) string {
	if strings.HasPrefix(s, "env:") {
		return s
	}
	scheme, _, ok := strings.Cut(s, "://")
	if !ok {
		return "••••••"
	}
	if tg, ok := ParseTelegramURL(s); ok {
		return "telegram://••••••@telegram?chats=" + strings.Join(tg.Chats, ",")
	}
	return scheme + "://••••••"
}

// Telegram — части адреса telegram://TOKEN@telegram?chats=…
type Telegram struct {
	Token string // секрет
	Chats []string
	Extra url.Values // остальные параметры shoutrrr: preview, parsemode и так далее
}

var (
	tgTokenRe = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)
	tgChatRe  = regexp.MustCompile(`^(-?[0-9]+|@[A-Za-z0-9_]+)$`)
)

// ValidTelegramToken проверяет вид токена бота.
func ValidTelegramToken(s string) bool { return tgTokenRe.MatchString(s) }

// ValidTelegramChat проверяет id чата или @имя канала.
func ValidTelegramChat(s string) bool { return tgChatRe.MatchString(s) }

// ParseTelegramURL разбирает адрес канала Telegram. Ошибка намеренно без текста: в адресе токен.
func ParseTelegramURL(s string) (Telegram, bool) {
	scheme, _, _ := strings.Cut(s, "://")
	if !strings.EqualFold(scheme, "telegram") {
		return Telegram{}, false
	}
	u, err := url.Parse(s)
	if err != nil || u.User == nil {
		return Telegram{}, false
	}
	t := Telegram{Token: u.User.Username(), Extra: u.Query()}
	if p, ok := u.User.Password(); ok {
		t.Token += ":" + p
	}
	for _, key := range []string{"chats", "channels"} {
		for _, v := range t.Extra[key] {
			for c := range strings.SplitSeq(v, ",") {
				if c = strings.TrimSpace(c); c != "" {
					t.Chats = append(t.Chats, c)
				}
			}
		}
		t.Extra.Del(key)
	}
	return t, ValidTelegramToken(t.Token)
}

// URL собирает адрес shoutrrr.
func (t Telegram) URL() string {
	s := "telegram://" + t.Token + "@telegram?chats=" + strings.Join(t.Chats, ",")
	if len(t.Extra) > 0 {
		s += "&" + t.Extra.Encode()
	}
	return s
}

// IsMasked сообщает, что URL получен из MaskURL и настоящего значения в нём нет.
func IsMasked(s string) bool {
	return s == HiddenSecret || strings.HasSuffix(s, "://"+HiddenSecret)
}
