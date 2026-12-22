package public

import (
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/store"
)

func TestBuildBanners(t *testing.T) {
	now := time.Date(2026, 12, 17, 14, 32, 10, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	snap := &config.Snapshot{Settings: config.Settings{Timezone: "UTC"}, Probes: []config.Probe{{ID: 1, Name: "Vaultwarden", FailThreshold: 3}}}
	tests := []struct {
		name        string
		down        []store.DownAlert
		failed      []store.ChannelAlert
		title, text string
	}{
		{"упала, сообщили", []store.DownAlert{{ProbeID: 1, StartedAt: *ago(3 * time.Minute), Cause: "timeout", NotifiedAt: ago(3 * time.Minute)}}, nil,
			"Vaultwarden has been down for 3 minutes.", "Timeout, three failures in a row. Notifications sent at 14:29."},
		{"упала только что, причины нет", []store.DownAlert{{ProbeID: 1, StartedAt: now}}, nil,
			"Vaultwarden has been down for less than a minute.", "Three failures in a row."},
		{"тихие часы", []store.DownAlert{{ProbeID: 1, StartedAt: *ago(21 * time.Hour), DeferredUntil: ago(-18 * time.Hour)}}, nil,
			"Vaultwarden has been down for 21 hours.", "Three failures in a row. Quiet hours, a digest will be sent on 18 Dec at 08:32."},
		{"пробы уже нет", []store.DownAlert{{ProbeID: 9, StartedAt: now}}, nil, "", ""},
		{"одно сообщение", nil, []store.ChannelAlert{{Channel: "Telegram, семья", Queued: 1, NextAt: ago(-2 * time.Minute)}},
			"One notification was not delivered.", "Channel “Telegram, семья”: next attempt at 14:34."},
		{"сутки прошли", nil, []store.ChannelAlert{{Channel: "tg", Since: *ago(26 * time.Hour), Dropped: 5}},
			"5 notifications were not delivered.", "Channel “tg” is not working, the failure started on 16 Dec at 12:32. Dropped after a day of attempts: 5."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := BuildBanners(nil, snap, tt.down, tt.failed, now)
			if tt.title == "" {
				if len(b) != 0 {
					t.Errorf("лишний баннер %+v", b)
				}
				return
			}
			if len(b) != 1 || b[0].Title != tt.title || b[0].Text != tt.text {
				t.Errorf("баннеры %+v", b)
			}
		})
	}
}
