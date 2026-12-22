package admin

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
)

// Form — значения и ошибки формы. После ошибки форма рисуется с тем, что ввёл пользователь.
type Form struct {
	Values url.Values
	Errors []FormError
	l      *i18n.Locale // язык ошибок
}

// FormError — ошибка одного поля: Msg уже переведён, Label — ключ перевода.
type FormError struct{ Name, Label, Msg string }

func newForm(kv ...string) *Form {
	f := &Form{Values: url.Values{}}
	for i := 0; i+1 < len(kv); i += 2 {
		f.Values.Set(kv[i], kv[i+1])
	}
	return f
}

// newForm — пустая форма, ошибки в которой пишутся на языке сайта.
func (h *Handler) newForm() *Form { return &Form{Values: url.Values{}, l: h.loc()} }

// Get возвращает значение поля без пробелов по краям.
func (f *Form) Get(name string) string { return strings.TrimSpace(f.Values.Get(name)) }

// On — галочка отмечена.
func (f *Form) On(name string) bool { return f.Values.Get(name) != "" }

// Has — среди значений поля есть v.
func (f *Form) Has(name, v string) bool { return slices.Contains(f.Values[name], v) }

// Err возвращает ошибку поля.
func (f *Form) Err(name string) string {
	for _, e := range f.Errors {
		if e.Name == name {
			return e.Msg
		}
	}
	return ""
}

// HasErr — есть ли ошибка хотя бы в одном из полей.
func (f *Form) HasErr(names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return f.Err(n) != "" })
}

// Fail добавляет ошибку поля; key и kv — как у Locale.T. Вторая ошибка того же поля не показывается.
func (f *Form) Fail(name, label, key string, kv ...any) {
	f.failText(name, label, f.l.T(key, kv...))
}

func (f *Form) failText(name, label, msg string) {
	if f.Err(name) == "" {
		f.Errors = append(f.Errors, FormError{Name: name, Label: label, Msg: msg})
	}
}

// OK — ошибок нет.
func (f *Form) OK() bool { return len(f.Errors) == 0 }

// Title — заголовок баннера: «Not saved: fix 3 fields.»
func (f *Form) Title() string {
	return f.l.N("Not saved: fix {n} field.", "Not saved: fix {n} fields.", len(f.Errors))
}

// List — список полей с ошибками: «Название, адрес, коды успеха.»
func (f *Form) List() string {
	var out []string
	for _, e := range f.Errors {
		if s := f.l.T(e.Label); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return f.l.T("{fields}.", "fields", upperFirst(f.l.List(out)))
}

func upperFirst(s string) string {
	for i, r := range s {
		return strings.ToUpper(string(r)) + s[i+len(string(r)):]
	}
	return s
}

// label — поле формы: имя в запросе и ключ перевода названия для баннера ошибок.
type label struct{ name, text string }

// addValidation переносит ошибки проверки настроек в поля формы. fields сопоставляет конец пути
// из config.Validate с полем. Возвращает ошибку, если это не ошибка проверки.
func (f *Form) addValidation(err error, fields map[string]label) error {
	if err == nil {
		return nil
	}
	var ve config.ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	for _, e := range ve {
		key := e.Path
		if i := strings.LastIndex(key, "]."); i >= 0 {
			key = key[i+2:]
		}
		l, ok := fields[key]
		if !ok {
			return fmt.Errorf("unexpected validation error: %w", err)
		}
		f.failText(l.name, l.text, upperFirst(f.l.Msg(e.Msg)))
	}
	return nil
}

// intField читает целое число от lo до hi. Пустое значение даёт def, а если def < 0, это ошибка.
func (f *Form) intField(l label, lo, hi, def int) int {
	s := f.Get(l.name)
	if s == "" && def >= 0 {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		f.Fail(l.name, l.text, "Enter a whole number from {min} to {max}", "min", lo, "max", hi)
		return max(def, lo)
	}
	return n
}

// Field — данные шаблона поля ввода.
type Field struct {
	ID, Name, Label, Value, Error string
	Size                          string // sm, md, lg, full: базовая ширина в ряду
	Hint, Type, Placeholder       string
	Autocomplete, List, InputMode string
	Required                      bool
}

// NewField собирает поле для шаблона. opts — «ключ=значение». Подпись, hint и example переводятся,
// placeholder показывается как есть.
func NewField(l *i18n.Locale, f *Form, size, name, label string, opts ...string) (Field, error) {
	fl := Field{ID: "f-" + name, Name: name, Label: l.T(label), Value: f.Values.Get(name), Error: f.Err(name), Size: size,
		Type: "text", Autocomplete: "off"}
	for _, o := range opts {
		k, v, _ := strings.Cut(o, "=")
		switch k {
		case "hint":
			fl.Hint = l.T(v)
		case "type":
			fl.Type = v
		case "placeholder":
			fl.Placeholder = v
		case "example":
			fl.Placeholder = l.T(v)
		case "autocomplete":
			fl.Autocomplete = v
		case "mode":
			fl.InputMode = v
		default:
			return fl, fmt.Errorf("field %s: unknown parameter %q", name, k)
		}
	}
	if fl.Type == "password" {
		fl.Value = "" // секреты обратно в страницу не попадают
	}
	return fl, nil
}
