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
		{"упала, сообщили", []store.DownAlert{{ProbeID: 1, StartedAt: *ago(3 * time.Minute), Cause: "таймаут", NotifiedAt: ago(3 * time.Minute)}}, nil,
			"Vaultwarden не отвечает 3 минуты.", "Таймаут, три неудачи подряд. Уведомления ушли в 14:29."},
		{"упала только что, причины нет", []store.DownAlert{{ProbeID: 1, StartedAt: now}}, nil,
			"Vaultwarden не отвечает меньше минуты.", "Три неудачи подряд."},
		{"тихие часы", []store.DownAlert{{ProbeID: 1, StartedAt: *ago(21 * time.Hour), DeferredUntil: ago(-18 * time.Hour)}}, nil,
			"Vaultwarden не отвечает 21 час.", "Три неудачи подряд. Тихие часы, сводка придёт 18.12 в 08:32."},
		{"пробы уже нет", []store.DownAlert{{ProbeID: 9, StartedAt: now}}, nil, "", ""},
		{"одно сообщение", nil, []store.ChannelAlert{{Channel: "Telegram, семья", Queued: 1, NextAt: ago(-2 * time.Minute)}},
			"Одно уведомление не доставлено.", "Канал «Telegram, семья», следующая попытка в 14:34."},
		{"сутки прошли", nil, []store.ChannelAlert{{Channel: "tg", Since: *ago(26 * time.Hour), Dropped: 5}},
			"5 уведомлений не доставлено.", "Канал «tg» не работает, сбой начался 16.12 в 12:32. Удалено после суток попыток: 5."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := BuildBanners(snap, tt.down, tt.failed, now)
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
