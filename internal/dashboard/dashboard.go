// Package dashboard строит view-model главной страницы: разделы и карточки-ссылки.
package dashboard

import (
	"html/template"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/icons"
)

// DefaultTitle — заголовок главной, если в настройках он пуст.
const DefaultTitle = "Homepage"

// defaultColor — цвет плитки, если у карточки он не задан.
const defaultColor = "#d3d1e4"

// mobileOpenSections — сколько первых разделов раскрыто в мобильном варианте.
const mobileOpenSections = 2

// View — данные шаблона главной.
type View struct {
	Title    string
	Date     string // «Thursday, 17 December» в поясе из настроек
	Sections []Section
	Empty    bool // карточек нет совсем
}

// Section — раздел с карточками.
type Section struct {
	Name  string
	Open  bool // раскрыт в мобильном варианте
	Cards []Card
}

// Card — карточка-ссылка.
type Card struct {
	Name        string
	URL         string
	Description string
	Color       string        // фон плитки, #rrggbb
	Foreground  string        // цвет встроенной иконки на плитке
	SVG         template.HTML // встроенная иконка, если своей нет
	ImageURL    string        // своя иконка
}

// Build собирает главную из снапшота. Своя иконка, которой нет на диске, заменяется на builtin:globe.
func Build(s *config.Snapshot, dir icons.Dir, now time.Time) View {
	v := View{Title: s.Settings.Title, Date: FormatDate(now.In(s.Settings.Location()))}
	if v.Title == "" {
		v.Title = DefaultTitle
	}
	for _, sec := range s.Sections {
		if len(sec.Cards) == 0 {
			continue
		}
		vs := Section{Name: sec.Name, Open: len(v.Sections) < mobileOpenSections}
		for _, c := range sec.Cards {
			vs.Cards = append(vs.Cards, NewCard(c, dir))
		}
		v.Sections = append(v.Sections, vs)
	}
	v.Empty = len(v.Sections) == 0
	return v
}

// NewCard собирает карточку: плитку с цветом, встроенную или свою иконку.
func NewCard(c config.Card, dir icons.Dir) Card {
	vc := Card{Name: c.Name, URL: c.URL, Description: c.Description, Color: c.Color}
	if vc.Color == "" {
		vc.Color = defaultColor
	}
	vc.Foreground = icons.TileForeground(vc.Color)
	name := icons.Fallback
	switch {
	case icons.IsOwnName(c.Icon):
		if ver, ok := dir.Version(c.Icon); ok {
			vc.ImageURL = "/icons/" + c.Icon + "?v=" + ver
			return vc
		}
	case strings.HasPrefix(c.Icon, icons.BuiltinPrefix):
		name = strings.TrimPrefix(c.Icon, icons.BuiltinPrefix)
	}
	svg, ok := icons.BuiltinSVG(name)
	if !ok {
		svg, _ = icons.BuiltinSVG(icons.Fallback)
	}
	// Иконки вшиты в бинарник и доверены, поэтому вставляются в HTML как есть.
	vc.SVG = template.HTML(strings.Replace(svg, "<svg ", `<svg aria-hidden="true" focusable="false" `, 1)) //nolint:gosec
	return vc
}

// FormatDate пишет дату: «Thursday, 17 December».
func FormatDate(t time.Time) string { return t.Format("Monday, 2 January") }

// FormatDay пишет день и месяц: «17 December».
func FormatDay(t time.Time) string { return t.Format("2 January") }
