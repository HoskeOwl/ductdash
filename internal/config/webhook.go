package config

import (
	"net/url"
	"regexp"
	"strings"
)

// Services that are set up with a webhook address copied from the service.
const (
	ServiceDiscord = "discord"
	ServiceSlack   = "slack"
)

var (
	discordHookRe = regexp.MustCompile(`^https://(?:(?:ptb|canary)\.)?discord(?:app)?\.com/api/(?:v[0-9]+/)?webhooks/([0-9]+)/([A-Za-z0-9_-]+)/?(?:\?(.*))?$`)
	slackHookRe   = regexp.MustCompile(`^https://hooks\.slack\.com/services/([A-Z0-9]{9,})/([A-Z0-9]{9,})/([A-Za-z0-9]{24,})/?$`)
	discordURLRe  = regexp.MustCompile(`^discord://[A-Za-z0-9_-]+@[0-9]+/?(?:\?.*)?$`)
	slackURLRe    = regexp.MustCompile(`^slack://hook:[A-Z0-9]{9,}-[A-Z0-9]{9,}-[A-Za-z0-9]{24,}@webhook/?(?:\?.*)?$`)
)

// ChannelURL turns a webhook address copied from Discord or Slack into a shoutrrr address.
// Any other address is returned as is.
func ChannelURL(s string) string {
	if m := discordHookRe.FindStringSubmatch(s); m != nil {
		out := "discord://" + m[2] + "@" + m[1]
		if q, err := url.ParseQuery(m[3]); err == nil && q.Get("thread_id") != "" {
			out += "?" + url.Values{"thread_id": {q.Get("thread_id")}}.Encode()
		}
		return out
	}
	if m := slackHookRe.FindStringSubmatch(s); m != nil {
		return "slack://hook:" + strings.Join(m[1:], "-") + "@webhook"
	}
	return s
}

// WebhookService returns the service of a Discord or Slack webhook address in either form.
// For other addresses, including a Slack bot token, it returns an empty string.
func WebhookService(s string) string {
	s = ChannelURL(s)
	switch {
	case discordURLRe.MatchString(s):
		return ServiceDiscord
	case slackURLRe.MatchString(s):
		return ServiceSlack
	}
	return ""
}
