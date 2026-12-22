package admin

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
)

// CodeClass is a class of HTTP codes in the form: a checkbox for the whole class and for individual codes.
type CodeClass struct {
	Value   string // 200-299
	Name    string // "All 2xx"
	Checked bool
	Codes   []GroupChoice
}

// httpClasses are the code classes and the common codes within them. The rest are typed into "Other codes".
var httpClasses = []struct {
	value, name string
	codes       []int
}{
	{"200-299", i18n.K("All 2xx"), []int{200, 201, 202, 204, 206}},
	{"300-399", i18n.K("All 3xx"), []int{301, 302, 303, 304, 307, 308}},
	{"400-499", i18n.K("All 4xx"), []int{400, 401, 403, 404, 405, 429}},
	{"500-599", i18n.K("All 5xx"), []int{500, 501, 502, 503, 504}},
}

// splitCodes splits a code string into checkboxes and the remainder for the "Other codes" field.
func splitCodes(s string) (boxes []string, other string) {
	var rest []string
	for part := range strings.SplitSeq(s, ",") {
		part = strings.ReplaceAll(strings.TrimSpace(part), " ", "")
		if part == "" {
			continue
		}
		known := false
		for _, c := range httpClasses {
			n, err := strconv.Atoi(part)
			known = known || part == c.value || err == nil && slices.Contains(c.codes, n)
		}
		if known {
			boxes = append(boxes, part)
		} else {
			rest = append(rest, part)
		}
	}
	return boxes, strings.Join(rest, ",")
}

// joinCodes builds a code string from the checkboxes and the "Other codes" field. Individual codes
// of a checked class are redundant: the range covers them.
func joinCodes(f *Form) string {
	var parts []string
	for _, c := range httpClasses {
		if f.Has("code", c.value) {
			parts = append(parts, c.value)
			continue
		}
		for _, n := range c.codes {
			if v := strconv.Itoa(n); f.Has("code", v) {
				parts = append(parts, v)
			}
		}
	}
	if other := f.Get("codes"); other != "" {
		for part := range strings.SplitSeq(other, ",") {
			parts = append(parts, strings.TrimSpace(part))
		}
	}
	slices.SortStableFunc(parts, func(a, b string) int { return cmp.Compare(a[:min(3, len(a))], b[:min(3, len(b))]) })
	return strings.Join(slices.Compact(parts), ",")
}

func codeClasses(l *i18n.Locale, f *Form) []CodeClass {
	var out []CodeClass
	for _, c := range httpClasses {
		v := CodeClass{Value: c.value, Name: l.T(c.name), Checked: f.Has("code", c.value)}
		for _, n := range c.codes {
			s := strconv.Itoa(n)
			v.Codes = append(v.Codes, GroupChoice{Value: s, Name: s, Note: http.StatusText(n), Checked: f.Has("code", s)})
		}
		out = append(out, v)
	}
	return out
}

// codesNow is what is selected: visible while the codes section is collapsed.
func codesNow(l *i18n.Locale, f *Form) string {
	if f.Get("type") == config.ProbeGRPC {
		if f.On("any_grpc") {
			return l.T("all codes")
		}
		return l.List(f.Values["grpc_codes"])
	}
	if f.On("any_code") {
		return l.T("any code")
	}
	return l.List(strings.Split(joinCodes(f), ","))
}

// Domain expiry check modes.
const (
	domainOff    = "off"
	domainAuto   = "auto"
	domainCustom = "custom"
)

func parseDomain(f *Form) string {
	switch f.Get("domain_mode") {
	case domainAuto:
		return domainAuto
	case domainCustom:
		d := strings.ToLower(f.Get("domain"))
		if !strings.Contains(d, ".") || strings.ContainsAny(d, "/:@ ?#") {
			f.Fail("domain", "domain", "Enter a name like example.com")
		}
		return d
	}
	return domainOff
}
