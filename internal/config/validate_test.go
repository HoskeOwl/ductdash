package config

import (
	"errors"
	"strings"
	"testing"
)

func validSnapshot() *Snapshot {
	return &Snapshot{
		Settings: Settings{Title: "Дом", Timezone: "Europe/Belgrade"},
		Sections: []Section{{Name: "Медиа", Cards: []Card{
			{Name: "Jellyfin", URL: "https://jf.lan", Icon: "builtin:media", Color: "#7b5cff"},
		}}},
		Channels: []Channel{{Name: "tg", URL: "env:DUCTDASH_TG_URL"}},
		Groups:   []Group{{Name: "admin", Channels: []string{"tg"}, Events: []string{"down", "up"}}},
		Probes: []Probe{{
			Name: "jf", Type: ProbeHTTP, Target: "https://jf.lan/health", TimeoutMS: 5000,
			FailThreshold: 3, OKThreshold: 1, HTTP: &HTTPSpec{}, Notify: []string{"admin"},
		}},
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(s *Snapshot)
		want   string // substring of the error path; empty means no errors
	}{
		{"корректный", func(*Snapshot) {}, ""},
		{"часовой пояс", func(s *Snapshot) { s.Settings.Timezone = "Mars/Base" }, "dashboard.timezone"},
		{"тема", func(s *Snapshot) { s.Settings.Theme = "pink" }, "dashboard.theme"},
		{"пустой раздел", func(s *Snapshot) { s.Sections[0].Name = " " }, ".name"},
		{"повтор раздела", func(s *Snapshot) { s.Sections = append(s.Sections, Section{Name: "Медиа"}) }, "already exists"},
		{"ссылка карточки", func(s *Snapshot) { s.Sections[0].Cards[0].URL = "javascript:alert(1)" }, ".url"},
		{"цвет", func(s *Snapshot) { s.Sections[0].Cards[0].Color = "red" }, ".color"},
		{"иконка", func(s *Snapshot) { s.Sections[0].Cards[0].Icon = "../../etc/passwd" }, ".icon"},
		{"своя иконка", func(s *Snapshot) { s.Sections[0].Cards[0].Icon = "card-3.png" }, ""},
		{"тип пробы", func(s *Snapshot) { s.Probes[0].Type = "icmp" }, ".type"},
		{"цель gRPC", func(s *Snapshot) { s.Probes[0].Type, s.Probes[0].GRPC = ProbeGRPC, &GRPCSpec{} }, ".target"},
		{"таймаут больше интервала", func(s *Snapshot) { s.Probes[0].IntervalS, s.Probes[0].TimeoutMS = 2, 3000 }, ".timeout"},
		{"таймаут больше общего интервала", func(s *Snapshot) { s.Settings.DefaultIntervalS, s.Probes[0].TimeoutMS = 2, 3000 }, ".timeout"},
		{"интервал больше суток", func(s *Snapshot) { s.Probes[0].IntervalS = 86401 }, ".interval"},
		{"порог", func(s *Snapshot) { s.Probes[0].FailThreshold = 0 }, ".fail_threshold"},
		{"коды HTTP", func(s *Snapshot) { s.Probes[0].HTTP.SuccessCodes = "200-209,301,*" }, ""},
		{"неверные коды HTTP", func(s *Snapshot) { s.Probes[0].HTTP.SuccessCodes = "300-200" }, ".success_codes"},
		{"порог деградации", func(s *Snapshot) { s.Probes[0].HTTP.DegradedMS = -1 }, ".degraded_after"},
		{"коды gRPC", func(s *Snapshot) {
			s.Probes[0].Type, s.Probes[0].Target = ProbeGRPC, "10.0.0.1:9090"
			s.Probes[0].GRPC = &GRPCSpec{SuccessCodes: []string{"OK", "UNIMPLEMENTED"}}
		}, ""},
		{"неверные коды gRPC", func(s *Snapshot) {
			s.Probes[0].Type, s.Probes[0].Target = ProbeGRPC, "10.0.0.1:9090"
			s.Probes[0].GRPC = &GRPCSpec{SuccessCodes: []string{"SERVING"}}
		}, ".success_codes"},
		{"нет группы", func(s *Snapshot) { s.Probes[0].Notify = []string{"x"} }, ".notify"},
		{"проба в блоке", func(s *Snapshot) { s.Blocks, s.Probes[0].Block = []Block{{Name: "Медиа"}}, "Медиа" }, ""},
		{"нет блока", func(s *Snapshot) { s.Probes[0].Block = "x" }, ".block"},
		{"блок без имени", func(s *Snapshot) { s.Blocks = []Block{{Name: " "}} }, "probe_blocks[ ].name"},
		{"повтор блока", func(s *Snapshot) { s.Blocks = []Block{{Name: "A"}, {Name: "A"}} }, "already exists"},
		{"нет канала", func(s *Snapshot) { s.Groups[0].Channels = []string{"x"} }, ".channels"},
		{"событие", func(s *Snapshot) { s.Groups[0].Events = []string{"boom"} }, ".events"},
		{"нет событий", func(s *Snapshot) { s.Groups[0].Events = nil }, ".events"},
		{"тихие часы", func(s *Snapshot) {
			s.Groups[0].QuietFrom, s.Groups[0].QuietTo, s.Groups[0].QuietMode = "25:00", "08:00", "silent"
		}, ".quiet_hours"},
		{"режим тихих часов", func(s *Snapshot) {
			s.Groups[0].QuietFrom, s.Groups[0].QuietTo, s.Groups[0].QuietMode = "23:00", "08:00", "loud"
		}, ".mode"},
		{"env без имени", func(s *Snapshot) { s.Channels[0].URL = "env:" }, ".url"},
		{"скрытый URL", func(s *Snapshot) { s.Channels[0].URL = MaskURL("telegram://t@telegram") }, ".url"},
		{"URL канала", func(s *Snapshot) { s.Channels[0].URL = "telegram://TOKEN@telegram?chats=1" }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validSnapshot()
			tt.mutate(s)
			err := Validate(s)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("неожиданная ошибка: %v", err)
				}
				return
			}
			var ve ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("ожидалась ValidationError, получено %v", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ошибка %q не содержит %q", err, tt.want)
			}
		})
	}
}

func TestChannelErrorHidesToken(t *testing.T) {
	s := validSnapshot()
	s.Channels[0].URL = "SECRET-TOKEN-without-scheme"
	if err := Validate(s); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("ошибка %v", err)
	}
}

func TestMaskURL(t *testing.T) {
	tests := []struct{ in, want string }{
		{"env:DUCTDASH_TG_URL", "env:DUCTDASH_TG_URL"},
		{"telegram://123:abc@telegram?chats=1", "telegram://" + HiddenSecret},
		{"garbage", HiddenSecret},
	}
	for _, tt := range tests {
		if got := MaskURL(tt.in); got != tt.want {
			t.Errorf("MaskURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if tt.in != tt.want && !IsMasked(MaskURL(tt.in)) {
			t.Errorf("IsMasked(MaskURL(%q)) = false", tt.in)
		}
	}
}
