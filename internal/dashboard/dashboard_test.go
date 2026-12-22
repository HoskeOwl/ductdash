package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
)

func TestFormatDate(t *testing.T) {
	tests := []struct {
		t    time.Time
		want string
	}{
		{time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC), "Thursday, 17 December"},
		{time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC), "Sunday, 4 January"},
		{time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), "Friday, 1 May"},
	}
	for _, tt := range tests {
		if got := i18n.English().LongDate(tt.t); got != tt.want {
			t.Errorf("FormatDate(%v) = %q, want %q", tt.t, got, tt.want)
		}
	}
}

func TestBuild(t *testing.T) {
	dir := icons.NewDir(t.TempDir())
	if err := os.MkdirAll(string(dir), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(string(dir), "card-2.png"), []byte("png"), 0o640); err != nil {
		t.Fatal(err)
	}
	snap := &config.Snapshot{
		Settings: config.Settings{Timezone: "Asia/Tokyo"},
		Sections: []config.Section{
			{Name: "Пустой"},
			{Name: "A", Cards: []config.Card{
				{ID: 1, Name: "router", URL: "https://r.lan", Icon: "builtin:router", Color: "#7b5cff"},
				{ID: 2, Name: "own", URL: "https://o.lan", Icon: "card-2.png"},
				{ID: 3, Name: "lost", URL: "https://l.lan", Icon: "card-3.svg"},
			}},
			{Name: "B", Cards: []config.Card{{Name: "b", URL: "https://b.lan"}}},
			{Name: "C", Cards: []config.Card{{Name: "c", URL: "https://c.lan"}}},
		},
	}
	// 23:30 UTC on 16 December is already the 17th in Tokyo.
	v := Build(nil, snap, dir, time.Date(2026, 12, 16, 23, 30, 0, 0, time.UTC))
	if v.Title != DefaultTitle || v.Date != "Thursday, 17 December" || v.Empty {
		t.Fatalf("view = %+v", v)
	}
	if len(v.Sections) != 3 || v.Sections[0].Name != "A" {
		t.Fatalf("пустой раздел не скрыт: %+v", v.Sections)
	}
	if !v.Sections[0].Open || !v.Sections[1].Open || v.Sections[2].Open {
		t.Errorf("раскрыты не первые два раздела")
	}
	c := v.Sections[0].Cards
	if !strings.Contains(string(c[0].SVG), `aria-hidden="true"`) || c[0].Foreground != "#ffffff" {
		t.Errorf("встроенная иконка: %+v", c[0])
	}
	if !strings.HasPrefix(c[1].ImageURL, "/icons/card-2.png?v=") || c[1].SVG != "" || c[1].Color != defaultColor {
		t.Errorf("своя иконка: %+v", c[1])
	}
	globe, _ := icons.BuiltinSVG(icons.Fallback)
	if c[2].ImageURL != "" || !strings.Contains(string(c[2].SVG), globe[strings.Index(globe, ">")+1:]) {
		t.Errorf("потерянная иконка не заменена на globe: %+v", c[2])
	}
	if e := Build(nil, &config.Snapshot{}, dir, time.Now()); !e.Empty {
		t.Error("пустой снапшот не помечен Empty")
	}
}
