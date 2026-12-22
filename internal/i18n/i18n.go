// Package i18n переводит интерфейс сайта.
//
// Ключ перевода — английский текст из шаблона или кода, поэтому без перевода строка остаётся
// английской. Язык — это один файл locales/<код>.json. Файлы вшиты в бинарник, а ещё свои файлы
// читаются из каталога данных: новый язык не требует ни правки кода, ни пересборки.
//
// Нулевой *Locale рабочий и означает английский.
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

// Default — язык, на котором написаны ключи.
const Default = "en"

// Locale — один язык интерфейса. После загрузки не меняется.
type Locale struct {
	Code string // en, pt, zh: имя файла без расширения
	tag  language.Tag
	file
}

// file — содержимое locales/<код>.json.
type file struct {
	Name      string `json:"name"` // название языка на нём самом
	Dir       string `json:"dir"`  // ltr или rtl
	Decimal   string `json:"decimal"`
	Thousands string `json:"thousands"`
	ListSep   string `json:"list_separator"`
	SentSep   string `json:"sentence_separator"`
	// Months стоят в той форме, в которой пишутся рядом с числом: «17 декабря».
	Months      []string `json:"months"`
	MonthsShort []string `json:"months_short"`
	Weekdays    []string `json:"weekdays"` // с воскресенья
	// Numbers — слова для чисел от одного; пусто — цифры.
	Numbers  []string        `json:"numbers"`
	Messages map[string]text `json:"messages"`
}

// text — перевод: одна строка или формы числа по правилам CLDR (one, few, many, other…).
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

// english собирается один раз: им пишутся уведомления, CLI и всё, что ещё не переведено.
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

// English возвращает английский язык.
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

// Msg — сообщение, которое ещё не переведено: ошибка проверки настроек и подобное.
// Как error и String даёт английский текст.
type Msg struct {
	Key  string
	Args []any // имя, значение, имя, значение…
}

// M создаёт сообщение.
func M(key string, kv ...any) Msg { return Msg{Key: key, Args: kv} }

func (m Msg) String() string { return English().Msg(m) }
func (m Msg) Error() string  { return m.String() }

// K отмечает ключ, который переводится позже. По этой отметке тест находит непереведённые строки.
func K(key string) string { return key }

// source убирает из ключа пояснение: «status|Down» — слово Down в значении состояния.
func source(key string) string {
	if ctx, s, ok := strings.Cut(key, "|"); ok && ctx != "" && !strings.Contains(ctx, " ") {
		return s
	}
	return key
}

// T переводит строку и подставляет значения вместо {имя}. Ключа нет в файле — остаётся английский.
func (l *Locale) T(key string, kv ...any) string {
	l = l.orEnglish()
	s := source(key)
	if t, ok := l.Messages[key]; ok && t.one != "" {
		s = t.one
	}
	return l.fill(s, kv)
}

// N переводит строку с числом. Ключ — форма many. {n} — само число, его запись можно
// заменить, передав значение n.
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

// Msg переводит отложенное сообщение.
func (l *Locale) Msg(m Msg) string { return l.T(m.Key, m.Args...) }

// Err переводит ошибку, если внутри неё есть Msg, иначе отдаёт её текст как есть.
func (l *Locale) Err(err error) string {
	var m Msg
	if errors.As(err, &m) {
		return l.Msg(m)
	}
	return err.Error()
}

// fill подставляет значения. Повторное имя не заменяет первое. Подставленный текст ещё раз
// не разбирается: в названии пробы может стоять {n}.
func (l *Locale) fill(s string, kv []any) string {
	if len(kv) == 0 || !strings.Contains(s, "{") {
		return s
	}
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		v := fmt.Sprint(kv[i+1])
		if l.Dir == "rtl" && v != "" {
			// Имена и адреса обычно латинские: изоляция не даёт им перемешать порядок слов.
			v = "\u2068" + v + "\u2069"
		}
		pairs = append(pairs, "{"+fmt.Sprint(kv[i])+"}", v)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// Split переводит строку и делит её на части до и после {имя}: между ними шаблон ставит разметку.
func (l *Locale) Split(key, name string) [2]string {
	a, b, _ := strings.Cut(l.T(key), "{"+name+"}")
	return [2]string{a, b}
}

var (
	placeholderRe = regexp.MustCompile(`\\\{([a-z]+)\\\}`)
	patterns      sync.Map // ключ → *regexp.Regexp
)

// Match переводит готовый английский текст, например причину сбоя из базы: ищет среди keys
// строку, из которой он получен. Незнакомый текст возвращается как есть.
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

// Number ставит в записи дробного числа свой десятичный знак.
func (l *Locale) Number(s string) string {
	return strings.Replace(s, ".", l.orEnglish().Decimal, 1)
}

// Count — небольшое число словом, если в языке заданы слова, иначе цифрами.
func (l *Locale) Count(n int) string {
	if w := l.orEnglish().Numbers; n >= 1 && n <= len(w) {
		return w[n-1]
	}
	return strconv.Itoa(n)
}

// Grouped разбивает целое число на разряды.
func (l *Locale) Grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + l.orEnglish().Thousands + s[i:]
	}
	return s
}

// List перечисляет через запятую.
func (l *Locale) List(items []string) string { return strings.Join(items, l.orEnglish().ListSep) }

// Sentences соединяет предложения без точки на конце.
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
	for i := 0; i < len(kv); i += 2 { // без изоляции: части даты стоят в порядке самого языка
		s = strings.Replace(s, "{"+kv[i].(string)+"}", fmt.Sprint(kv[i+1]), 1)
	}
	return s
}

// Keys возвращает ключи переводов по алфавиту.
func (l *Locale) Keys() []string {
	out := make([]string, 0, len(l.Messages))
	for k := range l.Messages {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
