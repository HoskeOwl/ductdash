package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
	"github.com/HoskeOwl/ductdash/internal/probe"
)

// FieldError is an error in a single settings field.
type FieldError struct {
	Path string // for example: dashboard.sections[Media].cards[Jellyfin].url
	Msg  i18n.Msg
}

// ValidationError collects all snapshot errors, not just the first one.
type ValidationError []FieldError

func (e ValidationError) Error() string {
	parts := make([]string, len(e))
	for i, fe := range e {
		parts[i] = fe.Path + ": " + fe.Msg.String()
	}
	return "invalid settings: " + strings.Join(parts, "; ")
}

// Notification group events.
var Events = []string{"down", "up", "degraded", "cert", "domain"}

var (
	colorRe   = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	langRe    = regexp.MustCompile(`^[A-Za-z]{2,8}(-[A-Za-z0-9]{1,8})*$`)
	clockRe   = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Probe interval limits.
const (
	MinIntervalS = 1
	MaxIntervalS = 24 * 60 * 60
)

// Retention period limits in days.
const (
	MaxRawDays  = 3 * 365
	MinLongDays = 7
	MaxLongDays = 5 * 365
)

// Validate checks the whole snapshot and returns a ValidationError or nil.
func Validate(s *Snapshot) error {
	var errs ValidationError
	addMsg := func(path string, m i18n.Msg) { errs = append(errs, FieldError{Path: path, Msg: m}) }
	add := func(path, key string, kv ...any) { addMsg(path, i18n.M(key, kv...)) }

	st := s.Settings
	if len([]rune(st.Title)) > 100 {
		add("dashboard.title", "must be 100 characters or fewer")
	}
	if st.Theme != "" && st.Theme != ThemeDark && st.Theme != ThemeLight && st.Theme != ThemeAuto {
		add("dashboard.theme", "must be dark, light, or auto")
	}
	if st.Timezone != "" {
		if _, err := time.LoadLocation(st.Timezone); err != nil {
			add("dashboard.timezone", "unknown time zone “{zone}”", "zone", st.Timezone)
		}
	}
	if st.Language != "" && !langRe.MatchString(st.Language) {
		add("dashboard.language", "must be a language code like en")
	}
	if st.DefaultIntervalS != 0 && (st.DefaultIntervalS < MinIntervalS || st.DefaultIntervalS > MaxIntervalS) {
		add("default_interval", "must be between 1 s and 24 h")
	}
	if d := st.RawDays(); d < 1 || d > MaxRawDays {
		add("retention_raw", "must be between {min} and {max} days", "min", 1, "max", MaxRawDays)
	}
	if d := st.HourlyDays(); d < MinLongDays || d > MaxLongDays {
		add("retention_hourly", "must be between {min} and {max} days", "min", MinLongDays, "max", MaxLongDays)
	} else if d < st.RawDays() {
		add("retention_hourly", "must not be shorter than the retention of all checks")
	}
	if d := st.IncidentsDays(); d < MinLongDays || d > MaxLongDays {
		add("retention_incidents", "must be between {min} and {max} days", "min", MinLongDays, "max", MaxLongDays)
	}
	if d := st.DomainWarn(); d < 1 || d > 365 {
		add("domain_warn", "must be between {min} and {max} days", "min", 1, "max", 365)
	}

	secNames := map[string]bool{}
	for _, sec := range s.Sections {
		p := fmt.Sprintf("dashboard.sections[%s]", sec.Name)
		if strings.TrimSpace(sec.Name) == "" {
			add(p+".name", "required")
		} else if secNames[sec.Name] {
			add(p+".name", "a section with this name already exists")
		}
		secNames[sec.Name] = true
		cardNames := map[string]bool{}
		for _, c := range sec.Cards {
			cp := fmt.Sprintf("%s.cards[%s]", p, c.Name)
			if strings.TrimSpace(c.Name) == "" {
				add(cp+".name", "required")
			} else if cardNames[c.Name] {
				add(cp+".name", "a card with this name already exists in the section")
			}
			cardNames[c.Name] = true
			if !validLink(c.URL) {
				add(cp+".url", "must be a link like https://…")
			}
			if c.Color != "" && !colorRe.MatchString(c.Color) {
				add(cp+".color", "the color must look like #rrggbb")
			}
			if !icons.Valid(c.Icon) {
				add(cp+".icon", "the icon must be builtin:<name> or card-<id>.svg|png|webp|ico")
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
			add(p+".name", "required")
		} else if chanNames[c.Name] {
			add(p+".name", "a channel with this name already exists")
		}
		chanNames[c.Name] = true
		if m := checkChannelURL(c.URL); m.Key != "" {
			addMsg(p+".url", m)
		}
	}
	seenGroups := map[string]bool{}
	for _, g := range s.Groups {
		p := fmt.Sprintf("notifications.groups[%s]", g.Name)
		if strings.TrimSpace(g.Name) == "" {
			add(p+".name", "required")
		} else if seenGroups[g.Name] {
			add(p+".name", "a group with this name already exists")
		}
		seenGroups[g.Name] = true
		for _, ch := range g.Channels {
			if !chanNames[ch] {
				add(p+".channels", "there is no channel “{name}”", "name", ch)
			}
		}
		if len(g.Events) == 0 {
			add(p+".events", "select at least one event")
		}
		for _, ev := range g.Events {
			if !slices.Contains(Events, ev) {
				add(p+".events", "unknown event “{name}”", "name", ev)
			}
		}
		if g.QuietFrom != "" || g.QuietTo != "" || g.QuietMode != "" {
			if !clockRe.MatchString(g.QuietFrom) || !clockRe.MatchString(g.QuietTo) {
				add(p+".quiet_hours", "the time must look like HH:MM")
			}
			if g.QuietMode != "silent" && g.QuietMode != "defer" {
				add(p+".quiet_hours.mode", "must be silent or defer")
			}
		}
		if g.RemindEvery < 0 {
			add(p+".remind_every", "must not be negative")
		}
	}

	blockNames := map[string]bool{}
	for _, b := range s.Blocks {
		p := fmt.Sprintf("probe_blocks[%s]", b.Name)
		if strings.TrimSpace(b.Name) == "" {
			add(p+".name", "required")
		} else if blockNames[b.Name] {
			add(p+".name", "a block with this name already exists")
		}
		blockNames[b.Name] = true
	}

	defInterval := st.DefaultIntervalS
	if defInterval == 0 {
		defInterval = DefaultIntervalS
	}
	probeNames := map[string]bool{}
	for _, pr := range s.Probes {
		p := fmt.Sprintf("probes[%s]", pr.Name)
		if strings.TrimSpace(pr.Name) == "" {
			add(p+".name", "required")
		} else if probeNames[pr.Name] {
			add(p+".name", "a probe with this name already exists")
		}
		probeNames[pr.Name] = true
		switch pr.Type {
		case ProbeHTTP:
			if !validLink(pr.Target) {
				add(p+".target", "must be an address like https://…")
			}
			if pr.HTTP == nil {
				add(p, "HTTP settings are missing")
			} else {
				if pr.HTTP.MaxRedirects != nil && *pr.HTTP.MaxRedirects < 0 {
					add(p+".max_redirects", "must not be negative")
				}
				if pr.HTTP.SuccessCodes != "" {
					if _, err := probe.ParseHTTPCodes(pr.HTTP.SuccessCodes); err != nil {
						addMsg(p+".success_codes", asMsg(err))
					}
				}
				if pr.HTTP.DegradedMS < 0 {
					add(p+".degraded_after", "must not be negative")
				}
			}
		case ProbeGRPC:
			if !validHostPort(pr.Target) {
				add(p+".target", "must be an address like host:port")
			}
			if pr.GRPC == nil {
				add(p, "gRPC settings are missing")
			} else {
				if len(pr.GRPC.SuccessCodes) > 0 {
					if _, err := probe.ParseGRPCCodes(pr.GRPC.SuccessCodes); err != nil {
						addMsg(p+".success_codes", asMsg(err))
					}
				}
				if pr.GRPC.DegradedMS < 0 {
					add(p+".degraded_after", "must not be negative")
				}
			}
		default:
			add(p+".type", "must be http or grpc")
		}
		interval := pr.IntervalS
		if interval == 0 {
			interval = defInterval
		} else if interval < MinIntervalS || interval > MaxIntervalS {
			add(p+".interval", "must be between 1 s and 24 h")
		}
		if pr.TimeoutMS <= 0 {
			add(p+".timeout", "must be greater than zero")
		} else if pr.TimeoutMS > interval*1000 {
			add(p+".timeout", "must not exceed the interval")
		}
		if pr.FailThreshold < 1 {
			add(p+".fail_threshold", "must be at least 1")
		}
		if pr.OKThreshold < 1 {
			add(p+".ok_threshold", "must be at least 1")
		}
		if pr.Block != "" && !blockNames[pr.Block] {
			add(p+".block", "there is no block “{name}”", "name", pr.Block)
		}
		for _, g := range pr.Notify {
			if !groupNames[g] {
				add(p+".notify", "there is no group “{name}”", "name", g)
			}
		}
	}

	if len(errs) == 0 {
		return nil
	}
	return errs
}

// ValidColor checks a tile color of the form #rrggbb.
func ValidColor(s string) bool { return colorRe.MatchString(s) }

// NormalizeColor converts #RGB or #RRGGBB to #rrggbb. Anything else is returned
// in lower case as is, settings validation will find the error.
func NormalizeColor(s string) string {
	s = strings.ToLower(s)
	if len(s) == 4 && s[0] == '#' {
		return string([]byte{'#', s[1], s[1], s[2], s[2], s[3], s[3]})
	}
	return s
}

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

// asMsg extracts the translatable message from a code parsing error.
func asMsg(err error) i18n.Msg {
	var m i18n.Msg
	if errors.As(err, &m) {
		return m
	}
	return i18n.M(err.Error())
}

// checkChannelURL validates a channel URL. The message does not contain the URL itself: it holds a token.
func checkChannelURL(s string) i18n.Msg {
	if name, ok := strings.CutPrefix(s, "env:"); ok {
		if !envNameRe.MatchString(name) {
			return i18n.M("env: must be followed by an environment variable name")
		}
		return i18n.Msg{}
	}
	if IsMasked(s) {
		return i18n.M("the URL is hidden in exports: enter it again or use env:NAME")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return i18n.M("must be a URL like telegram://TOKEN@telegram?chats=… or env:NAME")
	}
	return i18n.Msg{}
}

// HiddenSecret replaces everything after the scheme of a channel URL in the export.
const HiddenSecret = "hidden-secret"

// MaskURL hides the channel token. env:NAME contains no secret and stays as is.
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

// DisplayURL is the channel address for the admin panel. For Telegram only the chat ids are visible,
// in other channels the secret may be anywhere, so only the scheme is visible.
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

// Telegram holds the parts of the address telegram://TOKEN@telegram?chats=…
type Telegram struct {
	Token string // secret
	Chats []string
	Extra url.Values // other shoutrrr parameters: preview, parsemode and so on
}

var (
	tgTokenRe = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)
	tgChatRe  = regexp.MustCompile(`^(-?[0-9]+|@[A-Za-z0-9_]+)$`)
)

// ValidTelegramToken checks the format of a bot token.
func ValidTelegramToken(s string) bool { return tgTokenRe.MatchString(s) }

// ValidTelegramChat checks a chat id or a channel @name.
func ValidTelegramChat(s string) bool { return tgChatRe.MatchString(s) }

// ParseTelegramURL parses a Telegram channel address. The error deliberately has no text: the address contains a token.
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

// URL builds the shoutrrr address.
func (t Telegram) URL() string {
	s := "telegram://" + t.Token + "@telegram?chats=" + strings.Join(t.Chats, ",")
	if len(t.Extra) > 0 {
		s += "&" + t.Extra.Encode()
	}
	return s
}

// IsMasked reports that the URL came from MaskURL and does not contain the real value.
func IsMasked(s string) bool {
	return s == HiddenSecret || strings.HasSuffix(s, "://"+HiddenSecret)
}
