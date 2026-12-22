package config

import "testing"

func TestChannelURL(t *testing.T) {
	const slackKey = "abcdefghijklmnopqrstuvwx"
	tests := []struct{ in, want, service string }{
		{"https://discord.com/api/webhooks/123456/ab-C_d", "discord://ab-C_d@123456", ServiceDiscord},
		{"https://discordapp.com/api/webhooks/123456/abc/", "discord://abc@123456", ServiceDiscord},
		{"https://canary.discord.com/api/v10/webhooks/123456/abc?wait=true&thread_id=77", "discord://abc@123456?thread_id=77", ServiceDiscord},
		{"discord://abc@123456?username=nas", "discord://abc@123456?username=nas", ServiceDiscord},
		{"https://hooks.slack.com/services/T00000000/B00000000/" + slackKey, "slack://hook:T00000000-B00000000-" + slackKey + "@webhook", ServiceSlack},
		{"slack://xoxb:123456789012-123456789012-" + slackKey + "@C001", "slack://xoxb:123456789012-123456789012-" + slackKey + "@C001", ""},
		{"https://discord.com.example.org/api/webhooks/1/abc", "https://discord.com.example.org/api/webhooks/1/abc", ""},
		{"https://discord.com/api/webhooks/123456", "https://discord.com/api/webhooks/123456", ""},
		{"https://hooks.slack.com/services/T1/B1/x", "https://hooks.slack.com/services/T1/B1/x", ""},
		{"telegram://1:a@telegram?chats=1", "telegram://1:a@telegram?chats=1", ""},
		{"env:NAME", "env:NAME", ""},
	}
	for _, tt := range tests {
		got := ChannelURL(tt.in)
		if got != tt.want {
			t.Errorf("ChannelURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if s := WebhookService(tt.in); s != tt.service {
			t.Errorf("WebhookService(%q) = %q, want %q", tt.in, s, tt.service)
		}
		if ChannelURL(got) != got {
			t.Errorf("ChannelURL(%q) is not stable", got)
		}
	}
}
