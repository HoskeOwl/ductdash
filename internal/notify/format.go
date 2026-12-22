package notify

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const (
	// discordSilent is the SUPPRESS_NOTIFICATIONS message flag: no push or desktop notification.
	discordSilent = 1 << 12
	// Discord rejects an embed with a title over 256 or a text over 4096 characters.
	discordTitleMax = 256
	discordTextMax  = 4096
)

type discordPayload struct {
	Username  string         `json:"username,omitempty"`
	AvatarURL string         `json:"avatar_url,omitempty"`
	Flags     int            `json:"flags,omitempty"`
	Embeds    []discordEmbed `json:"embeds"`
}

type discordEmbed struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Color       int    `json:"color"`
}

// kindStyle is the color of the Discord stripe and the mark before a Slack title.
func kindStyle(kind string) (color int, mark string) {
	switch kind {
	case KindDown, KindReminder:
		return 0xe5484d, "🔴"
	case KindUp:
		return 0x30a46c, "🟢"
	case KindDegraded, KindCert, KindDomain:
		return 0xf5a623, "🟠"
	}
	return 0x7c6fd6, "🔵"
}

// discordRaw returns the address and the JSON body for the shoutrrr raw mode. The usual mode makes
// a separate block of every line and cannot send a message without sound.
func discordRaw(rawURL string, m Message) (addr, body string, err error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", err
	}
	color, _ := kindStyle(m.Kind)
	p := discordPayload{Embeds: []discordEmbed{{
		Title:       truncateRunes(discordEscaper.Replace(m.Title), discordTitleMax),
		Description: truncateRunes(discordEscaper.Replace(m.Text), discordTextMax),
		Color:       color,
	}}}
	for key, vals := range u.Query() {
		switch strings.ToLower(key) { // shoutrrr does not apply these parameters in the raw mode
		case "username":
			p.Username = vals[0]
		case "avatar", "avatarurl":
			p.AvatarURL = vals[0]
		}
	}
	if m.Silent {
		p.Flags = discordSilent
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", "", fmt.Errorf("encoding the message: %w", err)
	}
	u.Path = "/raw"
	return u.String(), string(b), nil
}

// discordEscaper keeps names like my_nas_1 from turning into formatting.
var discordEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `_`, `\_`, `~`, `\~`, "`", "\\`", `|`, `\|`, `<`, `\<`, `[`, `\[`)

// slackEscaper replaces the control characters of Slack: without it <!channel> in a name would call everyone.
var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// slackText is the whole message as one text: phones show only this field in a notification.
func slackText(m Message) string {
	_, mark := kindStyle(m.Kind)
	s := mark + " *" + slackEscaper.Replace(m.Title) + "*"
	if m.Text != "" {
		s += "\n" + slackEscaper.Replace(truncate(m.Text, maxBytes))
	}
	return s
}

// truncateRunes cuts the text to n characters.
func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
