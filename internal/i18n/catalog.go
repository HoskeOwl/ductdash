package i18n

import (
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
)

// DirName is the directory for custom translations inside the data directory.
const DirName = "locales"

// Option is a language in the settings list.
type Option struct{ Code, Name string }

// Catalog holds the available languages. Only the language the site is showing now is kept in memory.
type Catalog struct {
	log  *slog.Logger
	from map[string]fs.FS // code → where to read <code>.json from
	list []Option
	def  string

	mu  sync.Mutex
	cur *Locale
}

// Builtin returns only the embedded languages.
func Builtin() *Catalog { return Load("", slog.New(slog.DiscardHandler)) }

// Load collects the embedded languages and the <code>.json files from dir (empty means without it). A custom file
// replaces the embedded one with the same code. A broken file is skipped: it must not bring the site down.
func Load(dir string, log *slog.Logger) *Catalog {
	c := &Catalog{log: log, from: map[string]fs.FS{}, def: Default}
	names := map[string]string{}
	add := func(fsys fs.FS, where string) {
		files, _ := fs.Glob(fsys, "*.json")
		for _, f := range files {
			code := strings.TrimSuffix(f, ".json")
			l, err := read(fsys, code)
			if err != nil {
				log.Error("translation file skipped", "file", path.Join(where, f), "err", err)
				continue
			}
			c.from[code], names[code] = fsys, l.Name
		}
	}
	builtin, err := fs.Sub(builtinFS, "locales")
	if err != nil {
		panic(fmt.Errorf("built-in locales: %w", err))
	}
	add(builtin, "built-in")
	if dir != "" {
		add(os.DirFS(dir), dir)
	}
	for code, name := range names {
		c.list = append(c.list, Option{code, name})
	}
	slices.SortFunc(c.list, func(a, b Option) int { return strings.Compare(a.Code, b.Code) })
	return c
}

func read(fsys fs.FS, code string) (*Locale, error) {
	b, err := fs.ReadFile(fsys, code+".json")
	if err != nil {
		return nil, err
	}
	return parse(code, b)
}

// Options returns the languages sorted by code.
func (c *Catalog) Options() []Option { return c.list }

// Find maps a language string to a code from the catalog: PT, pt_BR.UTF-8 and pt-BR give pt
// if there is no separate pt-BR file. An empty string means there is no such language.
func (c *Catalog) Find(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), ".")
	s = strings.ReplaceAll(s, "_", "-")
	base, _, _ := strings.Cut(s, "-")
	for _, want := range []string{s, base} {
		for _, o := range c.list {
			if want != "" && strings.EqualFold(o.Code, want) {
				return o.Code
			}
		}
	}
	return ""
}

// SetDefault sets the language used until one is selected in the settings. It is called before the server starts.
func (c *Catalog) SetDefault(s string) error {
	code := c.Find(s)
	if code == "" {
		codes := make([]string, len(c.list))
		for i, o := range c.list {
			codes[i] = o.Code
		}
		return fmt.Errorf("there is no language %q, available: %s", s, strings.Join(codes, ", "))
	}
	c.def = code
	return nil
}

// DefaultName is the name of the default language.
func (c *Catalog) DefaultName() string {
	i := slices.IndexFunc(c.list, func(o Option) bool { return o.Code == c.def })
	return c.list[i].Name
}

// Pick returns the language from the settings, or the default one if none is selected or its file is gone.
func (c *Catalog) Pick(code string) *Locale {
	fsys, ok := c.from[code]
	if !ok {
		code, fsys = c.def, c.from[c.def]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur != nil && c.cur.Code == code {
		return c.cur
	}
	l, err := read(fsys, code)
	if err != nil {
		c.log.Error("reading the translation file", "language", code, "err", err)
		return English()
	}
	c.cur = l
	return l
}
