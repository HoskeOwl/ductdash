// Package dashboard builds the home page view model: sections and link cards.
package dashboard

import (
	"html/template"
	"strings"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
)

// DefaultTitle is the home page title used when it is empty in the settings.
var DefaultTitle = i18n.K("Homepage")

// defaultColor is the tile color used when the card does not set one.
const defaultColor = "#d3d1e4"

// mobileOpenSections is how many first sections are expanded in the mobile variant.
const mobileOpenSections = 2

// View is the home page template data.
type View struct {
	Title    string
	Date     string // "Thursday, 17 December" in the time zone from the settings
	Sections []Section
	Empty    bool // there are no cards at all
}

// Section is a section with cards.
type Section struct {
	Name  string
	Open  bool // expanded in the mobile variant
	Cards []Card
}

// Card is a link card.
type Card struct {
	Name        string
	URL         string
	Description string
	Color       string        // tile background, #rrggbb
	Foreground  string        // color of the built-in icon on the tile
	SVG         template.HTML // built-in icon, if there is no custom one
	ImageURL    string        // custom icon
}

// Build builds the home page from a snapshot. A custom icon missing on disk is replaced with builtin:globe.
func Build(l *i18n.Locale, s *config.Snapshot, dir icons.Dir, now time.Time) View {
	v := View{Title: s.Settings.Title, Date: l.LongDate(now.In(s.Settings.Location()))}
	if v.Title == "" {
		v.Title = l.T(DefaultTitle)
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

// NewCard builds a card: a colored tile with a built-in or custom icon.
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
	// The icons are embedded in the binary and trusted, so they are inserted into HTML as is.
	vc.SVG = template.HTML(strings.Replace(svg, "<svg ", `<svg aria-hidden="true" focusable="false" `, 1)) //nolint:gosec
	return vc
}
