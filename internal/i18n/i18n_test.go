package i18n_test

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/i18n"
)

func pick(t *testing.T, code string) *i18n.Locale {
	t.Helper()
	l := i18n.Builtin().Pick(code)
	if l.Code != code {
		t.Fatalf("выбран язык %q", l.Code)
	}
	return l
}

func TestPlural(t *testing.T) {
	const one, many = "{n} day", "{n} days"
	tests := []struct {
		code string
		n    int
		want string
	}{
		{"en", 1, "1 day"}, {"en", 0, "0 days"}, {"en", 21, "21 days"},
		{"ru", 1, "1 день"}, {"ru", 3, "3 дня"}, {"ru", 11, "11 дней"}, {"ru", 21, "21 день"}, {"ru", 25, "25 дней"},
		{"fr", 0, "0 jour"}, {"fr", 2, "2 jours"},
		{"zh", 1, "1 天"},
		{"ar", 1, "يوم واحد"}, {"ar", 2, "يومان"}, {"ar", 5, "\u20685\u2069 أيام"}, {"ar", 100, "\u2068100\u2069 يوم"},
	}
	for _, tt := range tests {
		if got := pick(t, tt.code).N(one, many, tt.n); got != tt.want {
			t.Errorf("%s %d: %q, нужно %q", tt.code, tt.n, got, tt.want)
		}
	}
}

func TestText(t *testing.T) {
	ru := pick(t, "ru")
	var none *i18n.Locale
	day := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	tests := []struct{ name, got, want string }{
		{"nil — английский", none.T("Card {name}", "name", "Plex"), "Card Plex"},
		{"пояснение ключа не видно", none.T("status|Down"), "Down"},
		{"перевод", ru.T("status|Down"), "Не работает"},
		{"ключа нет в файле", ru.T("Not {what} yet", "what", "here"), "Not here yet"},
		{"значение не разбирается ещё раз", none.T("{a} {b}", "a", "{b}", "b", "x"), "{b} x"},
		{"число", ru.Number("1.9"), "1,9"},
		{"разряды", none.Grouped(1234567), "1,234,567"},
		{"дата", ru.LongDate(day), "Четверг, 17 декабря"},
		{"дата по-английски", none.LongDate(day), "Thursday, 17 December"},
		{"дата по-китайски", pick(t, "zh").LongDate(day), "12月17日，星期四"},
		{"ошибка с сообщением", ru.Err(fmt.Errorf("x: %w", i18n.M("the file is empty"))), "файл пустой"},
		{"чужая ошибка", ru.Err(errors.New("yaml: line 2")), "yaml: line 2"},
		{"сообщение как ошибка", i18n.M("must be between {min} and {max} days", "min", 1, "max", 9).Error(), "must be between 1 and 9 days"},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s: %q, нужно %q", tt.name, tt.got, tt.want)
		}
	}
}

func TestMatch(t *testing.T) {
	keys := []string{"code {code} is not a success code", "code {code}", "timeout", "Response time {n} s"}
	ru := pick(t, "ru")
	for in, want := range map[string]string{
		"timeout":                        "таймаут",
		"code 502":                       "код 502",
		"code 502 is not a success code": "код 502 не входит в коды успеха",
		"Response time 1.9 s":            "Время ответа 1,9 с",
		"something else":                 "something else",
	} {
		if got := ru.Match(in, keys); got != want {
			t.Errorf("%q: %q, нужно %q", in, got, want)
		}
	}
}

func TestCatalog(t *testing.T) {
	dir := t.TempDir()
	list := `["1","2","3","4","5","6","7","8","9","10","11","12"]`
	for name, s := range map[string]string{
		"pt-BR.json":  `{"name":"Português (Brasil)","months":` + list + `,"months_short":` + list + `,"weekdays":["1","2","3","4","5","6","7"]}`,
		"it.json":     `{"name":"Italiano","months":[]}`,
		"broken.json": `{`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := i18n.Load(dir, slog.New(slog.DiscardHandler))
	for in, want := range map[string]string{"ru": "ru", "RU": "ru", "ru_RU.UTF-8": "ru", "pt-br": "pt-BR", "pt_PT": "pt", "it": "", "broken": "", "": "", "../en": ""} {
		if got := c.Find(in); got != want {
			t.Errorf("Find(%q) = %q, нужно %q", in, got, want)
		}
	}
	if err := c.SetDefault("xx"); err == nil {
		t.Error("незнакомый язык принят")
	}
	if got := c.Pick("").Code; got != "en" {
		t.Errorf("по умолчанию %q", got)
	}
	if err := c.SetDefault("ru_RU"); err != nil {
		t.Fatal(err)
	}
	if got := c.Pick("xx").Code; got != "ru" || c.DefaultName() != "Русский" {
		t.Errorf("по умолчанию %q, %q", got, c.DefaultName())
	}
	if c.Pick("es") != c.Pick("es") {
		t.Error("язык читается из файла при каждом обращении")
	}
}
