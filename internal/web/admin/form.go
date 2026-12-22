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

// Form holds the form values and errors. After an error the form is rendered with what the user entered.
type Form struct {
	Values url.Values
	Errors []FormError
	l      *i18n.Locale // language of the errors
}

// FormError is an error in a single field: Msg is already translated, Label is a translation key.
type FormError struct{ Name, Label, Msg string }

func newForm(kv ...string) *Form {
	f := &Form{Values: url.Values{}}
	for i := 0; i+1 < len(kv); i += 2 {
		f.Values.Set(kv[i], kv[i+1])
	}
	return f
}

// newForm is an empty form whose errors are written in the site language.
func (h *Handler) newForm() *Form { return &Form{Values: url.Values{}, l: h.loc()} }

// Get returns the field value without surrounding spaces.
func (f *Form) Get(name string) string { return strings.TrimSpace(f.Values.Get(name)) }

// On reports that a checkbox is checked.
func (f *Form) On(name string) bool { return f.Values.Get(name) != "" }

// Has reports that v is among the field values.
func (f *Form) Has(name, v string) bool { return slices.Contains(f.Values[name], v) }

// Err returns the field error.
func (f *Form) Err(name string) string {
	for _, e := range f.Errors {
		if e.Name == name {
			return e.Msg
		}
	}
	return ""
}

// HasErr reports whether at least one of the fields has an error.
func (f *Form) HasErr(names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return f.Err(n) != "" })
}

// Fail adds a field error; key and kv are the same as in Locale.T. A second error of the same field is not shown.
func (f *Form) Fail(name, label, key string, kv ...any) {
	f.failText(name, label, f.l.T(key, kv...))
}

func (f *Form) failText(name, label, msg string) {
	if f.Err(name) == "" {
		f.Errors = append(f.Errors, FormError{Name: name, Label: label, Msg: msg})
	}
}

// OK reports that there are no errors.
func (f *Form) OK() bool { return len(f.Errors) == 0 }

// Title is the banner heading: "Not saved: fix 3 fields."
func (f *Form) Title() string {
	return f.l.N("Not saved: fix {n} field.", "Not saved: fix {n} fields.", len(f.Errors))
}

// List is the list of fields with errors: "Name, address, success codes."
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

// label is a form field: its name in the request and the translation key of its title for the error banner.
type label struct{ name, text string }

// addValidation moves settings validation errors to form fields. fields maps the end of the path
// from config.Validate to a field. It returns an error if this is not a validation error.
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

// intField reads an integer from lo to hi. An empty value gives def, and if def < 0, it is an error.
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

// Field is the data for the input field template.
type Field struct {
	ID, Name, Label, Value, Error string
	Size                          string // sm, md, lg, full: base width in a row
	Hint, Type, Placeholder       string
	Autocomplete, List, InputMode string
	Required                      bool
}

// NewField builds a field for the template. opts are "key=value" pairs. The label, hint and example are translated,
// placeholder is shown as is.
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
		fl.Value = "" // secrets are not sent back to the page
	}
	return fl, nil
}
