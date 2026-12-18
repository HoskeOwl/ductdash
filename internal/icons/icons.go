// Package icons отвечает за иконки карточек: встроенный набор (embed) и свои файлы карточек.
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

// BuiltinPrefix — префикс имени встроенной иконки: builtin:router.
const BuiltinPrefix = "builtin:"

// Fallback — встроенная иконка, которой заменяется отсутствующая своя.
const Fallback = "globe"

// ownName — имя своей иконки, которое составляет сервер: card-<id>.<ext>.
var ownName = regexp.MustCompile(`^card-[1-9][0-9]*\.(svg|png|webp|ico)$`)

var builtin = loadBuiltin()

func loadBuiltin() map[string]string {
	entries, err := fs.ReadDir(builtinFS, "builtin")
	if err != nil {
		panic(fmt.Errorf("встроенные иконки: %w", err))
	}
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		b, err := builtinFS.ReadFile("builtin/" + e.Name())
		if err != nil {
			panic(fmt.Errorf("встроенная иконка %s: %w", e.Name(), err))
		}
		m[strings.TrimSuffix(e.Name(), ".svg")] = strings.TrimSpace(string(b))
	}
	return m
}

// BuiltinNames возвращает имена встроенных иконок по алфавиту.
func BuiltinNames() []string {
	names := make([]string, 0, len(builtin))
	for n := range builtin {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// BuiltinSVG возвращает разметку встроенной иконки без префикса builtin:.
func BuiltinSVG(name string) (string, bool) {
	s, ok := builtin[name]
	return s, ok
}

// IsOwnName сообщает, похоже ли имя на свою иконку карточки.
func IsOwnName(name string) bool { return ownName.MatchString(name) }

// Valid проверяет имя иконки из настроек: пусто, builtin:<имя> или card-<id>.<ext>.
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

// Dir — каталог своих иконок внутри каталога данных.
type Dir string

// NewDir возвращает каталог $HOMEWATCH_DATA/icons.
func NewDir(dataDir string) Dir { return Dir(filepath.Join(dataDir, "icons")) }

// Path возвращает путь к своей иконке или false, если имя не из тех, что составляет сервер.
// Имя проверяется регуляркой, поэтому выйти за пределы каталога нельзя.
func (d Dir) Path(name string) (string, bool) {
	if !IsOwnName(name) {
		return "", false
	}
	return filepath.Join(string(d), name), true
}

// Version возвращает метку версии своей иконки для URL (меняется при замене файла)
// или false, если файла нет.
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

// TileForeground подбирает цвет встроенной иконки на плитке цвета bg (#rrggbb):
// тёмный #17172b или белый — тот, у которого контраст с фоном выше.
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

// luminance считает относительную яркость по WCAG 2.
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
