package icons

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"strings"
)

// Ошибки разбора SVG.
const (
	ErrSVG     = UploadError("Не удалось прочитать SVG. Сохраните его заново как обычный SVG в UTF-8")
	errSVGDeep = UploadError("В SVG слишком много вложенных элементов")
)

const (
	svgNS    = "http://www.w3.org/2000/svg"
	xlinkNS  = "http://www.w3.org/1999/xlink"
	maxDepth = 200
)

// svgElements — разрешённые элементы. Всё остальное удаляется вместе с содержимым:
// script, foreignObject, image, a, анимация, чужие пространства имён.
var svgElements = set(`svg g defs symbol use title desc path circle ellipse rect line polyline polygon
	text tspan textPath linearGradient radialGradient stop clipPath mask pattern marker style switch
	filter feBlend feColorMatrix feComponentTransfer feComposite feConvolveMatrix feDiffuseLighting
	feDisplacementMap feDistantLight feDropShadow feFlood feFuncA feFuncB feFuncG feFuncR feGaussianBlur
	feMerge feMergeNode feMorphology feOffset fePointLight feSpecularLighting feSpotLight feTile feTurbulence`)

func set(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(s) {
		m[f] = true
	}
	return m
}

var (
	cssURLRe  = regexp.MustCompile(`(?i)url\s*\(\s*['"]?\s*([^\s'")]?)`)
	attrName  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)
	schemeRe  = regexp.MustCompile(`(?i)(javascript|vbscript|data)\s*:`)
	xmlEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "\n", "&#10;", "\t", "&#9;", "\r", "&#13;")
)

// safeCSS пропускает стили только со ссылками внутрь документа. Обратная косая черта в CSS
// позволяет спрятать url() и @import, поэтому такие стили отбрасываются целиком.
func safeCSS(s string) bool {
	if strings.ContainsRune(s, '\\') || strings.Contains(strings.ToLower(s), "@import") ||
		strings.Contains(strings.ToLower(s), "expression(") || strings.Contains(strings.ToLower(s), "image-set(") || schemeRe.MatchString(s) {
		return false
	}
	for _, m := range cssURLRe.FindAllStringSubmatch(s, -1) {
		if m[1] != "#" {
			return false
		}
	}
	return true
}

// SanitizeSVG разбирает SVG и собирает его заново только из разрешённых элементов и атрибутов:
// без скриптов, обработчиков on*, внешних ссылок, DOCTYPE и комментариев.
func SanitizeSVG(data []byte) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	var (
		out   bytes.Buffer
		stack []xml.Name
		skip  int // глубина внутри удаляемого элемента
		style *strings.Builder
		root  bool
	)
	for {
		// RawToken оставляет префиксы имён как есть, парность тегов проверяем сами.
		tok, err := dec.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrSVG
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) == 0 && (root || t.Name.Local != "svg" || t.Name.Space != "") {
				return nil, ErrSVG
			}
			if len(stack) >= maxDepth {
				return nil, errSVGDeep
			}
			stack = append(stack, t.Name)
			if skip > 0 || style != nil || t.Name.Space != "" || !svgElements[t.Name.Local] {
				skip++
				continue
			}
			root = true
			if t.Name.Local == "style" {
				style = &strings.Builder{}
				continue
			}
			writeStart(&out, t, len(stack) == 1)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1] != t.Name {
				return nil, ErrSVG
			}
			stack = stack[:len(stack)-1]
			if skip > 0 {
				skip--
				continue
			}
			if style != nil {
				if css := style.String(); safeCSS(css) {
					out.WriteString("<style>" + escapeText(css) + "</style>")
				}
				style = nil
				continue
			}
			out.WriteString("</" + t.Name.Local + ">")
		case xml.CharData:
			switch {
			case skip > 0 || len(stack) == 0:
			case style != nil:
				style.Write(t)
			default:
				out.WriteString(escapeText(string(t)))
			}
		}
	}
	if !root || len(stack) != 0 {
		return nil, ErrSVG
	}
	return out.Bytes(), nil
}

func escapeText(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func writeStart(out *bytes.Buffer, t xml.StartElement, root bool) {
	out.WriteString("<" + t.Name.Local)
	if root {
		out.WriteString(` xmlns="` + svgNS + `" xmlns:xlink="` + xlinkNS + `"`)
	}
	seen := map[string]bool{}
	for _, a := range t.Attr {
		name := a.Name.Local
		lower := strings.ToLower(name)
		switch {
		case a.Name.Space == "xlink" && name == "href":
			name = "xlink:href"
			fallthrough
		case a.Name.Space == "" && lower == "href":
			if !strings.HasPrefix(strings.TrimSpace(a.Value), "#") {
				continue
			}
		case a.Name.Space != "" || lower == "xmlns" || strings.HasPrefix(lower, "on") || !attrName.MatchString(name):
			continue
		case !safeCSS(a.Value):
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out.WriteString(" " + name + `="` + xmlEscape.Replace(a.Value) + `"`)
	}
	out.WriteString(">")
}
