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

// DirName — каталог своих переводов внутри каталога данных.
const DirName = "locales"

// Option — язык в списке настроек.
type Option struct{ Code, Name string }

// Catalog — доступные языки. В памяти держится только язык, который сейчас показывает сайт.
type Catalog struct {
	log  *slog.Logger
	from map[string]fs.FS // код → откуда читать файл <код>.json
	list []Option
	def  string

	mu  sync.Mutex
	cur *Locale
}

// Builtin возвращает только вшитые языки.
func Builtin() *Catalog { return Load("", slog.New(slog.DiscardHandler)) }

// Load собирает вшитые языки и файлы <код>.json из каталога dir (пусто — без него). Свой файл
// заменяет вшитый с тем же кодом. Файл с ошибкой пропускается: из-за него сайт падать не должен.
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

// Options возвращает языки по алфавиту кодов.
func (c *Catalog) Options() []Option { return c.list }

// Find приводит запись языка к коду из каталога: PT, pt_BR.UTF-8 и pt-BR дают pt,
// если отдельного файла pt-BR нет. Пустая строка — такого языка нет.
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

// SetDefault задаёт язык, пока он не выбран в настройках. Вызывается до запуска сервера.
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

// DefaultName — название языка по умолчанию.
func (c *Catalog) DefaultName() string {
	i := slices.IndexFunc(c.list, func(o Option) bool { return o.Code == c.def })
	return c.list[i].Name
}

// Pick возвращает язык из настроек, а если он не выбран или его файла больше нет — язык по умолчанию.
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
