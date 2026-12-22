// Package icons is responsible for card icons: the built-in set (embed) and custom card files.
package icons

import (
	"embed"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

//go:embed builtin/*.svg
var builtinFS embed.FS

// BuiltinPrefix is the prefix of a built-in icon name: builtin:router.
const BuiltinPrefix = "builtin:"

// Fallback is the built-in icon that replaces a missing custom one.
const Fallback = "globe"

// ownName is the custom icon name composed by the server: card-<id>.<ext>.
var ownName = regexp.MustCompile(`^card-[1-9][0-9]*\.(svg|png|webp|ico)$`)

var builtin = loadBuiltin()

func loadBuiltin() map[string]string {
	entries, err := fs.ReadDir(builtinFS, "builtin")
	if err != nil {
		panic(fmt.Errorf("built-in icons: %w", err))
	}
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		b, err := builtinFS.ReadFile("builtin/" + e.Name())
		if err != nil {
			panic(fmt.Errorf("built-in icon %s: %w", e.Name(), err))
		}
		m[strings.TrimSuffix(e.Name(), ".svg")] = strings.TrimSpace(string(b))
	}
	return m
}

// BuiltinNames returns the names of the built-in icons in alphabetical order.
func BuiltinNames() []string {
	names := make([]string, 0, len(builtin))
	for n := range builtin {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// BuiltinSVG returns the markup of a built-in icon, the name is given without the builtin: prefix.
func BuiltinSVG(name string) (string, bool) {
	s, ok := builtin[name]
	return s, ok
}

// IsOwnName reports whether the name looks like a custom card icon.
func IsOwnName(name string) bool { return ownName.MatchString(name) }

// Valid checks an icon name from the settings: empty, builtin:<name> or card-<id>.<ext>.
func Valid(name string) bool {
	if name == "" || IsOwnName(name) {
		return true
	}
	b, ok := strings.CutPrefix(name, BuiltinPrefix)
	if !ok {
		return false
	}
	_, ok = builtin[b]
	return ok
}

// Dir is the directory of custom icons inside the data directory.
type Dir string

// NewDir returns the $DUCTDASH_DATA/icons directory.
func NewDir(dataDir string) Dir { return Dir(filepath.Join(dataDir, "icons")) }

// Path returns the path to a custom icon, or false if the name is not one the server composes.
// The name is checked with a regular expression, so it cannot escape the directory.
func (d Dir) Path(name string) (string, bool) {
	if !IsOwnName(name) {
		return "", false
	}
	return filepath.Join(string(d), name), true
}

// Version returns the version tag of a custom icon for the URL (it changes when the file is replaced)
// or false if there is no file.
func (d Dir) Version(name string) (string, bool) {
	p, ok := d.Path(name)
	if !ok {
		return "", false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return strconv.FormatInt(st.ModTime().UnixNano(), 36) + "-" + strconv.FormatInt(st.Size(), 36), true
}

// TileForeground picks the color of a built-in icon on a tile of color bg (#rrggbb):
// dark #17172b or white, whichever has the higher contrast with the background.
func TileForeground(bg string) string {
	const dark, light = "#17172b", "#ffffff"
	l, ok := luminance(bg)
	if !ok {
		return dark
	}
	ld, _ := luminance(dark)
	cDark := (l + 0.05) / (ld + 0.05)
	cLight := (1 + 0.05) / (l + 0.05)
	if cLight > cDark {
		return light
	}
	return dark
}

// luminance computes the relative luminance according to WCAG 2.
func luminance(hex string) (float64, bool) {
	if len(hex) != 7 || hex[0] != '#' {
		return 0, false
	}
	var c [3]float64
	for i := range 3 {
		v, err := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		if err != nil {
			return 0, false
		}
		s := float64(v) / 255
		if s <= 0.04045 {
			s /= 12.92
		} else {
			s = math.Pow((s+0.055)/1.055, 2.4)
		}
		c[i] = s
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2], true
}
