package icons

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestPrepare(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 20)...)
	webp := []byte("RIFF\x00\x00\x00\x00WEBPVP8 ")
	ico := []byte{0, 0, 1, 0, 1, 0}
	svg := []byte(`<svg viewBox="0 0 1 1"><path d="M0 0"/></svg>`)
	big := append(bytes.Clone(png), make([]byte, MaxUpload)...)
	tests := []struct {
		name, file string
		data       []byte
		ext        string
		err        error
	}{
		{"png", "a.png", png, ".png", nil},
		{"расширение в верхнем регистре", "A.PNG", png, ".png", nil},
		{"webp", "a.webp", webp, ".webp", nil},
		{"ico", "a.ico", ico, ".ico", nil},
		{"svg", "a.svg", svg, ".svg", nil},
		{"путь в имени не важен", "../../etc/x.svg", svg, ".svg", nil},
		{"ровно предел", "a.png", big[:MaxUpload], ".png", nil},
		{"больше предела", "a.png", big[:MaxUpload+1], "", ErrTooBig},
		{"чужое расширение", "a.gif", []byte("GIF89a"), "", ErrFormat},
		{"двойное расширение", "a.svg.html", svg, "", ErrFormat},
		{"без расширения", "png", png, "", ErrFormat},
		{"html под видом png", "a.png", []byte("<html>"), "", ErrContent},
		{"html под видом svg", "a.svg", []byte("<html></html>"), "", ErrSVG},
		{"пустой", "a.png", nil, "", ErrEmpty},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ext, _, err := Prepare(tt.file, tt.data)
			if ext != tt.ext || !errors.Is(err, tt.err) {
				t.Errorf("Prepare = %q, %v; ожидалось %q, %v", ext, err, tt.ext, tt.err)
			}
		})
	}
}

func TestSanitizeSVG(t *testing.T) {
	const head = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"`
	tests := []struct{ name, in, want string }{
		{"обычный", `<?xml version="1.0"?><!-- x --><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9"><path d="M0 0"/></svg>`,
			head + ` viewBox="0 0 9 9"><path d="M0 0"></path></svg>`},
		{"скрипт", `<svg><script>alert(1)</script><g/></svg>`, head + `><g></g></svg>`},
		{"скрипт в другом регистре", `<svg><SCRIPT>alert(1)</SCRIPT></svg>`, head + `></svg>`},
		{"скрипт с префиксом", `<svg xmlns:s="http://www.w3.org/2000/svg"><s:script>alert(1)</s:script></svg>`, head + `></svg>`},
		{"обработчики", `<svg onload="a()"><path onClick="b()" d="M1"/></svg>`, head + `><path d="M1"></path></svg>`},
		{"внешняя ссылка", `<svg><use href="http://x/y#a"/><use xlink:href="//x"/><use href="#a"/></svg>`,
			head + `><use></use><use></use><use href="#a"></use></svg>`},
		{"картинка и foreignObject", `<svg><image href="http://x"/><foreignObject><b>1</b></foreignObject></svg>`, head + `></svg>`},
		{"ссылка a", `<svg><a href="javascript:alert(1)"><path d="M1"/></a></svg>`, head + `></svg>`},
		{"url в атрибуте", `<svg><path fill="url(#g)" d="1"/><path fill="url( 'http://x' )"/><path style="fill:url(//x)"/></svg>`,
			head + `><path fill="url(#g)" d="1"></path><path></path><path></path></svg>`},
		{"стиль", `<svg><style>.a{fill:red}</style><style>@import "x";</style><style>.b{fill:u\72l(x)}</style></svg>`,
			head + `><style>.a{fill:red}</style></svg>`},
		{"CDATA в стиле", `<svg><style><![CDATA[a>b{fill:red}]]></style></svg>`, head + `><style>a&gt;b{fill:red}</style></svg>`},
		{"анимация href", `<svg><set attributeName="href" to="javascript:x"/></svg>`, head + `></svg>`},
		{"спецсимволы", `<svg><title>a &lt;script&gt; &amp;</title></svg>`, head + `><title>a &lt;script&gt; &amp;</title></svg>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := SanitizeSVG([]byte(tt.in))
			if err != nil || string(got) != tt.want {
				t.Errorf("получено %s, %v\nожидалось %s", got, err, tt.want)
			}
		})
	}
	for name, in := range map[string]string{
		"не закрыт":       `<svg><g></svg>`,
		"не svg":          `<html><svg/></html>`,
		"сущности":        `<!DOCTYPE svg [<!ENTITY x "y">]><svg>&x;</svg>`,
		"два корня":       `<svg/><svg/>`,
		"пусто":           ``,
		"глубина":         `<svg>` + strings.Repeat("<g>", 300) + strings.Repeat("</g>", 300) + `</svg>`,
		"не XML":          "\x00\x01",
		"чужая кодировка": `<?xml version="1.0" encoding="windows-1251"?><svg/>`,
	} {
		if got, err := SanitizeSVG([]byte(in)); err == nil {
			t.Errorf("%s: принят, результат %s", name, got)
		}
	}
}

func TestWriteReplaceRemove(t *testing.T) {
	d := NewDir(t.TempDir())
	p, err := d.WriteTemp([]byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	if files, _ := d.Files(); len(files) != 0 {
		t.Errorf("временный файл виден как иконка: %v", files)
	}
	if err := p.Commit("../x.svg"); err == nil {
		t.Error("принято имя с путём")
	}
	name := OwnName(12, ".svg")
	if err := p.Commit(name); err != nil {
		t.Fatal(err)
	}
	p.Discard()
	path, _ := d.Path(name)
	if b, _ := os.ReadFile(path); string(b) != "one" {
		t.Errorf("в файле %q", b)
	}
	if files, _ := d.Files(); len(files) != 1 || files[0] != "card-12.svg" {
		t.Errorf("файлы %v", files)
	}
	for range 2 { // повторное удаление — не ошибка
		if err := d.Remove(name); err != nil {
			t.Error(err)
		}
	}
	p, _ = d.WriteTemp([]byte("two"))
	p.Discard()
	if e, _ := os.ReadDir(string(d)); len(e) != 0 {
		t.Errorf("остались файлы: %v", e)
	}
}
