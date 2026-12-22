// Package i18n translates the site interface.
//
// A translation key is the English text from a template or code, so a string without a translation stays
// in English. A language is a single file, locales/<code>.json. The files are embedded in the binary, and custom
// files are read from the data directory: a new language needs neither code changes nor a rebuild.
//
// A nil *Locale works and means English.
package i18n

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
)

//go:embed locales/*.json
var builtinFS embed.FS

// Default is the language the keys are written in.
const Default = "en"

// Locale is a single interface language. It does not change after loading.
type Locale struct {
	Code string // en, pt, zh: file name without the extension
	tag  language.Tag
	file
}

// file is the contents of locales/<code>.json.
type file struct {
	Name      string `json:"name"` // language name in the language itself
	Dir       string `json:"dir"`  // ltr or rtl
	Decimal   string `json:"decimal"`
	Thousands string `json:"thousands"`
	ListSep   string `json:"list_separator"`
	SentSep   string `json:"sentence_separator"`
	// Months are in the form used next to a number, such as the genitive in Russian.
	Months      []string `json:"months"`
	MonthsShort []string `json:"months_short"`
	Weekdays    []string `json:"weekdays"` // starting from Sunday
	// Numbers are the words for numbers starting from one; empty means digits.
	Numbers  []string        `json:"numbers"`
	Messages map[string]text `json:"messages"`
}

// text is a translation: a single string or plural forms by the CLDR rules (one, few, many, other…).
type text struct {
	one   string
	forms map[string]string
}

func (t *text) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &t.one)
	}
	if err := json.Unmarshal(b, &t.forms); err != nil {
		return errors.New("a translation must be a string or an object with plural forms")
	}
	if t.forms["other"] == "" {
		return errors.New(`plural forms must include "other"`)
	}
	return nil
}

// english is built once: it is used for the CLI and everything not translated yet.
var english = sync.OnceValue(func() *Locale {
	b, err := builtinFS.ReadFile("locales/" + Default + ".json")
	if err != nil {
		panic(fmt.Errorf("built-in locale: %w", err))
	}
	l, err := parse(Default, b)
	if err != nil {
		panic(fmt.Errorf("built-in locale: %w", err))
	}
	return l
})

// English returns the English language.
func English() *Locale { return english() }

func parse(code string, b []byte) (*Locale, error) {
	tag, err := language.Parse(code)
	if err != nil {
		return nil, fmt.Errorf("%q is not a language code", code)
	}
	l := &Locale{Code: code, tag: tag}
	if err := json.Unmarshal(b, &l.file); err != nil {
		return nil, err
	}
	if l.Name == "" {
		return nil, errors.New(`"name" is missing`)
	}
	if l.Dir == "" {
		l.Dir = "ltr"
	}
	if l.Dir != "ltr" && l.Dir != "rtl" {
		return nil, errors.New(`"dir" must be ltr or rtl`)
	}
	for _, x := range []struct {
		name string
		list []string
		want int
	}{{"months", l.Months, 12}, {"months_short", l.MonthsShort, 12}, {"weekdays", l.Weekdays, 7}} {
		if len(x.list) != x.want {
			return nil, fmt.Errorf("%q must have %d items", x.name, x.want)
		}
	}
	for _, x := range []struct {
		s   *string
		def string
	}{{&l.Decimal, "."}, {&l.Thousands, ","}, {&l.ListSep, ", "}, {&l.SentSep, ". "}} {
		if *x.s == "" {
			*x.s = x.def
		}
	}
	return l, nil
}

func (l *Locale) orEnglish() *Locale {
	if l == nil {
		return english()
	}
	return l
}

// Msg is a message that is not translated yet: a settings validation error and the like.
// As an error and as a String it gives the English text.
type Msg struct {
	Key  string
	Args []any // name, value, name, value…
}

// M creates a message.
func M(key string, kv ...any) Msg { return Msg{Key: key, Args: kv} }

func (m Msg) String() string { return English().Msg(m) }
func (m Msg) Error() string  { return m.String() }

// K marks a key that is translated later. The test uses this mark to find untranslated strings.
func K(key string) string { return key }

// source removes the hint from a key: "status|Down" is the word Down in the sense of a state.
func source(key string) string {
	if ctx, s, ok := strings.Cut(key, "|"); ok && ctx != "" && !strings.Contains(ctx, " ") {
		return s
	}
	return key
}

// T translates a string and substitutes values for {name}. If the key is not in the file, the text stays in English.
func (l *Locale) T(key string, kv ...any) string {
	l = l.orEnglish()
	s := source(key)
	if t, ok := l.Messages[key]; ok && t.one != "" {
		s = t.one
	}
	return l.fill(s, kv)
}

// N translates a string with a number. The key is the many form. {n} is the number itself, its notation can be
// replaced by passing a value for n.
func (l *Locale) N(one, many string, n int, kv ...any) string {
	l = l.orEnglish()
	s := source(many)
	if n == 1 {
		s = source(one)
	}
	if t, ok := l.Messages[many]; ok {
		switch {
		case t.forms != nil:
			if s = t.forms[pluralForm(l.tag, n)]; s == "" {
				s = t.forms["other"]
			}
		case t.one != "":
			s = t.one
		}
	}
	return l.fill(s, append(kv, "n", n))
}

var formNames = map[plural.Form]string{plural.Zero: "zero", plural.One: "one", plural.Two: "two",
	plural.Few: "few", plural.Many: "many", plural.Other: "other"}

func pluralForm(tag language.Tag, n int) string {
	return formNames[plural.Cardinal.MatchPlural(tag, n, 0, 0, 0, 0)]
}

// Msg translates a deferred message.
func (l *Locale) Msg(m Msg) string { return l.T(m.Key, m.Args...) }

// Err translates an error if there is a Msg inside it, otherwise it returns the error text as is.
func (l *Locale) Err(err error) string {
	var m Msg
	if errors.As(err, &m) {
		return l.Msg(m)
	}
	return err.Error()
}

// fill substitutes the values. A repeated name does not replace the first one. The substituted text is not
// parsed again: a probe name may contain {n}.
func (l *Locale) fill(s string, kv []any) string {
	if len(kv) == 0 || !strings.Contains(s, "{") {
		return s
	}
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		v := fmt.Sprint(kv[i+1])
		if l.Dir == "rtl" && v != "" {
			// Names and addresses are usually Latin: isolation keeps them from mixing up the word order.
			v = "\u2068" + v + "\u2069"
		}
		pairs = append(pairs, "{"+fmt.Sprint(kv[i])+"}", v)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// Split translates a string and splits it into the parts before and after {name}: the template puts markup between them.
func (l *Locale) Split(key, name string) [2]string {
	a, b, _ := strings.Cut(l.T(key), "{"+name+"}")
	return [2]string{a, b}
}

var (
	placeholderRe = regexp.MustCompile(`\\\{([a-z]+)\\\}`)
	patterns      sync.Map // key → *regexp.Regexp
)

// Match translates ready English text, such as a failure cause from the database: among keys it looks for
// the string the text was made from. Unknown text is returned as is.
func (l *Locale) Match(s string, keys []string) string {
	l = l.orEnglish()
	if l.Code == Default {
		return s
	}
	for _, key := range keys {
		re, ok := patterns.Load(key)
		if !ok {
			re, _ = patterns.LoadOrStore(key, regexp.MustCompile(`(?s)^`+placeholderRe.ReplaceAllString(regexp.QuoteMeta(source(key)), `(?P<$1>.+)`)+`$`))
		}
		re1 := re.(*regexp.Regexp)
		m := re1.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		var kv []any
		for i, name := range re1.SubexpNames()[1:] {
			v := m[i+1]
			if name == "n" {
				v = l.Number(v)
			}
			kv = append(kv, name, v)
		}
		return l.T(key, kv...)
	}
	return s
}

// Number puts the language's own decimal separator into a decimal number.
func (l *Locale) Number(s string) string {
	return strings.Replace(s, ".", l.orEnglish().Decimal, 1)
}

// Count writes a small number as a word if the language defines words, otherwise in digits.
func (l *Locale) Count(n int) string {
	if w := l.orEnglish().Numbers; n >= 1 && n <= len(w) {
		return w[n-1]
	}
	return strconv.Itoa(n)
}

// Grouped splits an integer into digit groups.
func (l *Locale) Grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + l.orEnglish().Thousands + s[i:]
	}
	return s
}

// List joins the items with commas.
func (l *Locale) List(items []string) string { return strings.Join(items, l.orEnglish().ListSep) }

// Sentences joins sentences that have no final period.
func (l *Locale) Sentences(items []string) string { return strings.Join(items, l.orEnglish().SentSep) }

// LongDate — «Thursday, 17 December».
func (l *Locale) LongDate(t time.Time) string {
	l = l.orEnglish()
	return l.date("{weekday}, {day} {month}", t, "weekday", l.Weekdays[t.Weekday()], "month", l.Months[t.Month()-1])
}

// Day — «17 December».
func (l *Locale) Day(t time.Time) string {
	l = l.orEnglish()
	return l.date("{day} {month}", t, "month", l.Months[t.Month()-1])
}

// ShortDay — «17 Dec».
func (l *Locale) ShortDay(t time.Time) string {
	l = l.orEnglish()
	return l.date("short|{day} {month}", t, "month", l.MonthsShort[t.Month()-1])
}

func (l *Locale) date(key string, t time.Time, kv ...any) string {
	s := l.T(key)
	kv = append(kv, "day", t.Day())
	for i := 0; i < len(kv); i += 2 { // without isolation: the parts of a date follow the order of the language itself
		s = strings.Replace(s, "{"+kv[i].(string)+"}", fmt.Sprint(kv[i+1]), 1)
	}
	return s
}

// Keys returns the translation keys in alphabetical order.
func (l *Locale) Keys() []string {
	out := make([]string, 0, len(l.Messages))
	for k := range l.Messages {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
