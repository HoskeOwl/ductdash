package i18n_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/HoskeOwl/ductdash/internal/i18n"
)

var (
	placeholderRe = regexp.MustCompile(`\{[a-z]+\}`)
	tmplKeyRe     = regexp.MustCompile(`[({ ](?:t|tsplit) "([^"]+)"`)
	tmplFieldRe   = regexp.MustCompile(`\(field (?:\$?\.?[\w.]+) "\w+" "\w+" "([^"]+)"`)
	tmplOptRe     = regexp.MustCompile(`"(?:hint|example)=([^"]+)"`)
)

// siteKeys collects translation keys from code and templates. The value is true if the key varies with a number.
func siteKeys(t *testing.T) map[string]bool {
	t.Helper()
	keys := map[string]bool{}
	add := func(k string, plural bool) { keys[k] = keys[k] || plural }
	fset := token.NewFileSet()
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		switch {
		case strings.HasSuffix(p, ".html"):
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, re := range []*regexp.Regexp{tmplKeyRe, tmplFieldRe, tmplOptRe} {
				for _, m := range re.FindAllSubmatch(b, -1) {
					add(string(m[1]), false)
				}
			}
		case strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") && filepath.Base(filepath.Dir(p)) != "i18n":
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch fn := c.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				str := func(i int) (string, bool) {
					if i >= len(c.Args) {
						return "", false
					}
					lit, ok := c.Args[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return "", false
					}
					s, err := strconv.Unquote(lit.Value)
					return s, err == nil
				}
				arg := map[string]int{"T": 0, "K": 0, "M": 0, "Split": 0, "badRequest": 0, "UploadError": 0, "FinderError": 0,
					"N": 1, "Fail": 2, "add": 1}
				i, ok := arg[name]
				if !ok || name == "add" && filepath.Base(p) != "validate.go" {
					return true
				}
				if s, ok := str(i); ok {
					add(s, name == "N")
				}
				if name == "Fail" {
					if s, ok := str(1); ok {
						add(s, false)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Keys of the i18n package itself.
	for _, k := range []string{"{weekday}, {day} {month}", "{day} {month}", "short|{day} {month}"} {
		add(k, false)
	}
	return keys
}

func placeholders(s string) []string {
	out := placeholderRe.FindAllString(s, -1)
	slices.Sort(out)
	return slices.Compact(out)
}

// All embedded languages translate exactly the strings that are on the site.
func TestLocalesComplete(t *testing.T) {
	keys := siteKeys(t)
	if p := os.Getenv("I18N_KEYS_OUT"); p != "" { // list of keys for the translator of a new language
		var b strings.Builder
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			b.WriteString(strconv.FormatBool(keys[k]) + "\t" + k + "\n")
		}
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := i18n.Builtin()
	want := []string{"en", "zh", "hi", "es", "fr", "ar", "bn", "pt", "ru"}
	var codes []string
	for _, o := range c.Options() {
		codes = append(codes, o.Code)
	}
	if !slices.Equal(slices.Sorted(slices.Values(codes)), slices.Sorted(slices.Values(want))) {
		t.Errorf("языки %v, нужны %v", codes, want)
	}
	for _, code := range want[1:] {
		t.Run(code, func(t *testing.T) {
			l := c.Pick(code)
			if l.Code != code {
				t.Fatalf("выбран %q", l.Code)
			}
			have := l.Keys()
			for k := range keys {
				if !slices.Contains(have, k) {
					t.Errorf("нет перевода: %q", k)
				}
			}
			for _, k := range have {
				if _, ok := keys[k]; !ok {
					t.Errorf("лишний ключ: %q", k)
				}
			}
			need := l.PluralForms()
			for k, plural := range keys {
				forms := l.Forms(k)
				for form := range need {
					if _, ok := forms[form]; plural && !ok {
						t.Errorf("%q: нет формы %s", k, form)
					}
				}
				for form, s := range forms {
					got, want := placeholders(s), placeholders(k)
					// The singular form may do without a digit: "One message".
					if need[form] == 1 {
						digit := func(p string) bool { return p == "{n}" }
						got, want = slices.DeleteFunc(got, digit), slices.DeleteFunc(want, digit)
					}
					if !slices.Equal(got, want) {
						t.Errorf("%q (%s): подстановки %v, нужны %v", k, form, got, want)
					}
				}
			}
		})
	}
}

var (
	tmplCommentRe = regexp.MustCompile(`(?s)\{\{-?\s*/\*.*?\*/\s*-?\}\}`)
	tmplActionRe  = regexp.MustCompile(`\{\{.*?\}\}`)
	tmplTextRe    = regexp.MustCompile(`>([^<>]+)<|(?:aria-label|title)="([^"]+)"`)
	wordRe        = regexp.MustCompile(`[A-Za-z]{2}`)
)

// The templates have no text left that bypasses translation.
func TestTemplatesHaveNoBareText(t *testing.T) {
	err := filepath.WalkDir("../web/templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := tmplActionRe.ReplaceAllString(tmplCommentRe.ReplaceAllString(string(b), ""), "\x00")
		for _, m := range tmplTextRe.FindAllStringSubmatch(s, -1) {
			for part := range strings.SplitSeq(m[1]+m[2], "\x00") {
				part = strings.TrimSpace(part)
				if wordRe.MatchString(part) && !slices.Contains([]string{"Ductdash", "Telegram", "Discord", "Slack"}, part) { // names are not translated
					t.Errorf("%s: %q без перевода", p, part)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
