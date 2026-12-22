package yamlio

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
)

// Mode is the import mode.
type Mode string

// Import modes.
const (
	// ModeMerge adds new items and updates those matching by name, the rest is left alone.
	ModeMerge Mode = "merge"
	// ModeReplace makes the settings the same as in the file. Items matching by name keep their id.
	ModeReplace Mode = "replace"
)

// ParseMode checks the mode name.
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case ModeMerge, ModeReplace:
		return Mode(s), nil
	}
	return "", fmt.Errorf("import mode %q: must be merge or replace", s)
}

// Merge builds new settings from the current cur and the imported in.
// General settings missing from the YAML (theme, default interval) stay from cur.
// A channel URL hidden on export is replaced with the current URL of the channel with the same name.
func Merge(cur, in *config.Snapshot, mode Mode) *config.Snapshot {
	next := &config.Snapshot{Rev: cur.Rev, Settings: cur.Settings}

	switch mode {
	case ModeReplace:
		next.Settings.Title = in.Settings.Title
		next.Settings.Timezone = in.Settings.Timezone
	default:
		if in.Settings.Title != "" {
			next.Settings.Title = in.Settings.Title
		}
		if in.Settings.Timezone != "" {
			next.Settings.Timezone = in.Settings.Timezone
		}
	}

	// Sections and cards.
	curSec := map[string]config.Section{}
	for _, s := range cur.Sections {
		curSec[s.Name] = s
	}
	inSec := map[string]bool{}
	var sections []config.Section
	for _, s := range in.Sections {
		inSec[s.Name] = true
		old, ok := curSec[s.Name]
		ns := config.Section{ID: old.ID, Name: s.Name, Icon: s.Icon}
		if mode == ModeMerge && ok && s.Icon == "" {
			ns.Icon = old.Icon
		}
		oldCards := map[string]config.Card{}
		for _, c := range old.Cards {
			oldCards[c.Name] = c
		}
		inCards := map[string]bool{}
		for _, c := range s.Cards {
			inCards[c.Name] = true
			c.ID = oldCards[c.Name].ID
			ns.Cards = append(ns.Cards, c)
		}
		if mode == ModeMerge {
			for _, c := range old.Cards {
				if !inCards[c.Name] {
					ns.Cards = append(ns.Cards, c)
				}
			}
		}
		sections = append(sections, ns)
	}
	if mode == ModeMerge {
		// Sections missing from the file stay in their places before the new ones.
		var kept []config.Section
		for _, s := range cur.Sections {
			if !inSec[s.Name] {
				kept = append(kept, s)
				continue
			}
			i := slices.IndexFunc(sections, func(x config.Section) bool { return x.Name == s.Name })
			kept = append(kept, sections[i])
		}
		for _, s := range sections {
			if _, ok := curSec[s.Name]; !ok {
				kept = append(kept, s)
			}
		}
		sections = kept
	}
	next.Sections = sections

	next.Blocks = mergeNamed(cur.Blocks, in.Blocks, mode,
		func(b config.Block) string { return b.Name },
		func(b *config.Block, id int64) { b.ID = id },
		func(b config.Block) int64 { return b.ID })

	probes := slices.Clone(in.Probes)
	if mode == ModeMerge {
		// With a file without blocks, a probe stays where it was.
		curBlock := map[string]string{}
		for _, p := range cur.Probes {
			curBlock[p.Name] = p.Block
		}
		for i := range probes {
			if probes[i].Block == "" {
				probes[i].Block = curBlock[probes[i].Name]
			}
		}
	}
	next.Probes = mergeNamed(cur.Probes, probes, mode,
		func(p config.Probe) string { return p.Name },
		func(p *config.Probe, id int64) { p.ID = id },
		func(p config.Probe) int64 { return p.ID })

	curURL := map[string]string{}
	for _, c := range cur.Channels {
		curURL[c.Name] = c.URL
	}
	channels := make([]config.Channel, len(in.Channels))
	for i, c := range in.Channels {
		if config.IsMasked(c.URL) {
			if u, ok := curURL[c.Name]; ok {
				c.URL = u
			}
		}
		channels[i] = c
	}
	next.Channels = mergeNamed(cur.Channels, channels, mode,
		func(c config.Channel) string { return c.Name },
		func(c *config.Channel, id int64) { c.ID = id },
		func(c config.Channel) int64 { return c.ID })

	next.Groups = mergeNamed(cur.Groups, in.Groups, mode,
		func(g config.Group) string { return g.Name },
		func(g *config.Group, id int64) { g.ID = id },
		func(g config.Group) int64 { return g.ID })
	return next
}

// mergeNamed matches items by name and carries over the ids from the current ones.
func mergeNamed[T any](cur, in []T, mode Mode, name func(T) string, setID func(*T, int64), id func(T) int64) []T {
	curByName := map[string]T{}
	for _, c := range cur {
		curByName[name(c)] = c
	}
	inByName := map[string]bool{}
	out := make([]T, 0, len(cur)+len(in))
	if mode == ModeMerge {
		for _, c := range cur {
			out = append(out, c)
		}
	}
	for _, x := range in {
		inByName[name(x)] = true
		if old, ok := curByName[name(x)]; ok {
			setID(&x, id(old))
			if mode == ModeMerge {
				i := slices.IndexFunc(out, func(o T) bool { return name(o) == name(x) })
				out[i] = x
				continue
			}
		} else {
			setID(&x, 0)
		}
		out = append(out, x)
	}
	return out
}

// Change is a single row of the difference between settings.
type Change struct {
	Op     string // add, change, remove
	Kind   string // section, card, probe, channel, group, setting
	Name   string
	Detail string // what exactly will change, without secrets
}

func (c Change) String() string {
	sign := map[string]string{"add": "+", "change": "~", "remove": "-"}[c.Op]
	return fmt.Sprintf("%s %s %s", sign, c.Kind, c.Name)
}

// Diff lists what will be added, changed and deleted when going from a to b.
// The order of cards, sections, probes and their blocks also counts as a change.
// Details are written in the language l; nil means English.
func Diff(l *i18n.Locale, a, b *config.Snapshot) []Change {
	var out []Change
	if a.Settings.Title != b.Settings.Title {
		out = append(out, Change{Op: "change", Kind: "setting", Name: "title", Detail: was(l, a.Settings.Title, b.Settings.Title)})
	}
	if a.Settings.Timezone != b.Settings.Timezone {
		out = append(out, Change{Op: "change", Kind: "setting", Name: "timezone", Detail: was(l, a.Settings.Timezone, b.Settings.Timezone)})
	}

	secKey := func(s config.Section) string { return s.Name }
	out = append(out, diffNamed("section", a.Sections, b.Sections, secKey, func(x, y config.Section) bool {
		return x.Icon == y.Icon && indexOf(a.Sections, x.Name, secKey) == indexOf(b.Sections, y.Name, secKey)
	}, func(x, y *config.Section) string { return sectionDetail(l, x, y) })...)
	type cardRef struct {
		sec string
		pos int
		c   config.Card
	}
	flatten := func(s *config.Snapshot) []cardRef {
		var r []cardRef
		for _, sec := range s.Sections {
			for i, c := range sec.Cards {
				r = append(r, cardRef{sec.Name, i, c})
			}
		}
		return r
	}
	out = append(out, diffNamed("card", flatten(a), flatten(b),
		func(r cardRef) string { return r.sec + " / " + r.c.Name },
		func(x, y cardRef) bool {
			x.c.ID, y.c.ID, x.c.SectionID, y.c.SectionID, x.c.Sort, y.c.Sort = 0, 0, 0, 0, 0, 0
			return x.pos == y.pos && reflect.DeepEqual(x.c, y.c)
		}, func(x, y *cardRef) string {
			switch {
			case x == nil:
				return l.T("Section “{name}”", "name", y.sec)
			case y == nil:
				if icons.IsOwnName(x.c.Icon) {
					return l.T("Including its custom icon")
				}
				return l.T("Section “{name}”", "name", x.sec)
			}
			return cardDetail(l, x.c, y.c, x.pos != y.pos)
		})...)
	blockKey := func(b config.Block) string { return b.Name }
	movedBlocks := moved(a.Blocks, b.Blocks, blockKey)
	out = append(out, diffNamed("block", a.Blocks, b.Blocks, blockKey,
		func(x, _ config.Block) bool { return !movedBlocks[x.Name] }, func(x, y *config.Block) string { return blockDetail(l, x, y) })...)
	// The order of a probe matters only within its block.
	probeKey := func(p config.Probe) string { return p.Block + "\x00" + p.Name }
	movedProbes := map[string]bool{}
	for _, name := range append(blockNames(b), "") {
		in := func(ps []config.Probe) []config.Probe {
			return slices.DeleteFunc(slices.Clone(ps), func(p config.Probe) bool { return p.Block != name })
		}
		maps.Copy(movedProbes, moved(in(a.Probes), in(b.Probes), probeKey))
	}
	out = append(out, diffNamed("probe", a.Probes, b.Probes,
		func(p config.Probe) string { return p.Name },
		func(x, y config.Probe) bool {
			x.ID, y.ID = 0, 0
			return !movedProbes[probeKey(y)] && equalJSONish(x, y)
		}, func(x, y *config.Probe) string {
			return probeDetail(l, x, y, y != nil && movedProbes[probeKey(*y)])
		})...)
	out = append(out, diffNamed("channel", a.Channels, b.Channels,
		func(c config.Channel) string { return c.Name },
		func(x, y config.Channel) bool { return x.Type == y.Type && x.URL == y.URL }, func(x, y *config.Channel) string { return channelDetail(l, x, y) })...)
	out = append(out, diffNamed("group", a.Groups, b.Groups,
		func(g config.Group) string { return g.Name },
		func(x, y config.Group) bool { x.ID, y.ID = 0, 0; return equalJSONish(x, y) }, func(x, y *config.Group) string { return groupDetail(l, x, y) })...)
	return out
}

func blockNames(s *config.Snapshot) []string {
	out := make([]string, len(s.Blocks))
	for i, b := range s.Blocks {
		out[i] = b.Name
	}
	return out
}

// moved returns the items that are in different places in a and b. Only common items
// are considered: adding and deleting neighbors does not count as reordering.
func moved[T any](a, b []T, key func(T) string) map[string]bool {
	common := func(xs, other []T) []string {
		var out []string
		for _, x := range xs {
			if indexOf(other, key(x), key) >= 0 {
				out = append(out, key(x))
			}
		}
		return out
	}
	was, now := common(a, b), common(b, a)
	out := map[string]bool{}
	for i := range min(len(was), len(now)) {
		if was[i] != now[i] {
			out[was[i]], out[now[i]] = true, true
		}
	}
	return out
}

func indexOf[T any](xs []T, name string, key func(T) string) int {
	return slices.IndexFunc(xs, func(x T) bool { return key(x) == name })
}

// equalJSONish compares values, treating nil and an empty slice or map as equal.
func equalJSONish(x, y any) bool {
	return reflect.DeepEqual(normalize(reflect.ValueOf(x)), normalize(reflect.ValueOf(y)))
}

func normalize(v reflect.Value) any {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return nil
		}
		return normalize(v.Elem())
	case reflect.Struct:
		m := map[string]any{}
		for i := range v.NumField() {
			m[v.Type().Field(i).Name] = normalize(v.Field(i))
		}
		return m
	case reflect.Slice:
		if v.Len() == 0 {
			return nil
		}
		s := make([]any, v.Len())
		for i := range v.Len() {
			s[i] = normalize(v.Index(i))
		}
		return s
	case reflect.Map:
		if v.Len() == 0 {
			return nil
		}
		m := map[string]any{}
		for _, k := range v.MapKeys() {
			m[fmt.Sprint(k.Interface())] = normalize(v.MapIndex(k))
		}
		return m
	default:
		return v.Interface()
	}
}

func diffNamed[T any](kind string, a, b []T, key func(T) string, equal func(x, y T) bool, detail func(x, y *T) string) []Change {
	var out []Change
	inA := map[string]T{}
	for _, x := range a {
		inA[key(x)] = x
	}
	inB := map[string]bool{}
	for _, y := range b {
		inB[key(y)] = true
		x, ok := inA[key(y)]
		switch {
		case !ok:
			out = append(out, Change{Op: "add", Kind: kind, Name: key(y), Detail: detail(nil, &y)})
		case !equal(x, y):
			out = append(out, Change{Op: "change", Kind: kind, Name: key(y), Detail: detail(&x, &y)})
		}
	}
	for _, x := range a {
		if !inB[key(x)] {
			out = append(out, Change{Op: "remove", Kind: kind, Name: key(x), Detail: detail(&x, nil)})
		}
	}
	return out
}

// Applier saves the settings in a single transaction (store.Store).
type Applier interface {
	ApplySettings(ctx context.Context, fn func(cur *config.Snapshot) (*config.Snapshot, error)) (*config.Snapshot, error)
}

// Import applies the document in the given mode and returns the list of changes.
// If the settings fail validation, nothing changes.
func Import(ctx context.Context, a Applier, doc *Document, mode Mode) ([]Change, error) {
	in := ToSnapshot(doc)
	var changes []Change
	_, err := a.ApplySettings(ctx, func(cur *config.Snapshot) (*config.Snapshot, error) {
		next := Merge(cur, in, mode)
		changes = Diff(nil, cur, next)
		return next, nil
	})
	if err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}
	return changes, nil
}
