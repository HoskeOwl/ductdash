package admin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/HoskeOwl/ductdash/internal/alert"
	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/web/public"
)

const (
	pageProbeForm = "admin/probe_form"
	// maxCheck is the time limit of a check from the form: the general request timeout is 30 s.
	maxCheck = 25 * time.Second
)

func typeName(t string) string {
	if t == config.ProbeGRPC {
		return "gRPC"
	}
	return "HTTP"
}

func shortAddress(target string) string {
	for _, p := range []string{"https://", "http://"} {
		if rest, ok := strings.CutPrefix(target, p); ok {
			return strings.TrimSuffix(rest, "/")
		}
	}
	return target
}

// ProbeFormView is the probe form.
type ProbeFormView struct {
	ID       int64
	Title    string
	Paused   bool
	Form     *Form
	GRPC     bool
	Interval int // general interval: a hint for the empty field
	Methods  []string
	Codes    []string // gRPC
	Classes  []CodeClass
	CodesNow string // selected codes for the section heading
	CodesErr bool   // there is an error inside: the section is expanded
	Blocks   []config.Block
	Groups   []GroupChoice // notification groups
	Hidden   []HiddenField // fields of the other type: not lost when switching
	Advanced bool          // expand "Advanced"
	Check    *CheckView
}

// GroupChoice is a group with a checkbox.
type GroupChoice struct {
	Value, Name, Note string
	Checked           bool
	NoSilent          bool // a channel that cannot receive messages silently
}

// CheckView is the result of a trial check.
type CheckView struct {
	Status state.Status
	Head   string
	Text   string
	Error  string
}

var (
	httpFields = []string{"ok", "code", "codes", "any_code", "body", "method", "redirects", "headers", "cert_days", "domain_mode", "domain", "insecure"}
	grpcFields = []string{"service", "tls", "grpc_codes", "any_grpc"}
	methods    = []string{"GET", "HEAD", "POST"}
)

func decimal(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func orEmpty(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// newProbeValues are the field values of a new probe.
func newProbeValues() *Form {
	return newForm("type", config.ProbeHTTP, "timeout", decimal(config.DefaultTimeoutMS/1000.0),
		"fail", strconv.Itoa(config.DefaultFailThreshold), "ok", strconv.Itoa(config.DefaultOKThreshold),
		"code", config.DefaultHTTPCodes, "method", "GET", "redirects", strconv.Itoa(config.DefaultMaxRedirects),
		"cert_days", strconv.Itoa(config.DefaultCertWarnDays), "domain_mode", domainOff, "grpc_codes", config.DefaultGRPCCode)
}

func probeValues(s *config.Snapshot, p config.Probe) *Form {
	f := newProbeValues()
	set := f.Values.Set
	set("type", p.Type)
	set("name", p.Name)
	set("target", p.Target)
	set("interval", orEmpty(p.IntervalS))
	set("timeout", decimal(float64(p.TimeoutMS)/1000))
	set("fail", strconv.Itoa(p.FailThreshold))
	set("ok", strconv.Itoa(p.OKThreshold))
	if i := slices.IndexFunc(s.Blocks, func(b config.Block) bool { return b.Name == p.Block }); i >= 0 {
		set("block", strconv.FormatInt(s.Blocks[i].ID, 10))
	}
	for _, g := range s.Groups {
		if slices.Contains(p.Notify, g.Name) {
			f.Values.Add("group", strconv.FormatInt(g.ID, 10))
		}
	}
	if x := p.HTTP; x != nil {
		if strings.TrimSpace(x.SuccessCodes) == probe.AnyCode {
			f.Values.Del("code")
			set("any_code", "1")
		} else {
			boxes, other := splitCodes(x.SuccessCodes)
			f.Values["code"] = boxes
			set("codes", other)
		}
		set("body", x.BodyContains)
		set("degraded", orEmpty(x.DegradedMS))
		if x.Method != "" {
			set("method", x.Method)
		}
		if x.MaxRedirects != nil {
			set("redirects", strconv.Itoa(*x.MaxRedirects))
		}
		keys := make([]string, 0, len(x.Headers))
		for k := range x.Headers {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for i, k := range keys {
			keys[i] = k + ": " + x.Headers[k]
		}
		set("headers", strings.Join(keys, "\n"))
		if x.CertWarnDays > 0 {
			set("cert_days", strconv.Itoa(x.CertWarnDays))
		}
		switch x.Domain {
		case "", domainOff:
		case domainAuto:
			set("domain_mode", domainAuto)
		default:
			set("domain_mode", domainCustom)
			set("domain", x.Domain)
		}
		if x.TLSSkipVerify {
			set("insecure", "1")
		}
	}
	if x := p.GRPC; x != nil {
		set("service", x.Service)
		set("degraded", orEmpty(x.DegradedMS))
		if x.TLS {
			set("tls", "1")
		}
		if slices.Contains(x.SuccessCodes, probe.AnyCode) {
			set("any_grpc", "1")
			f.Values.Del("grpc_codes")
		} else if len(x.SuccessCodes) > 0 {
			f.Values["grpc_codes"] = slices.Clone(x.SuccessCodes)
		}
	}
	return f
}

func (h *Handler) probeFormView(id int64, f *Form) ProbeFormView {
	s, l := h.Config.Get(), h.loc()
	v := ProbeFormView{ID: id, Title: l.T("New probe"), Form: f, GRPC: f.Get("type") == config.ProbeGRPC,
		Interval: s.Settings.Interval(), Methods: methods, Codes: probe.GRPCCodeNames(), Classes: codeClasses(l, f), CodesNow: codesNow(l, f), Blocks: s.Blocks,
		CodesErr: f.HasErr("codes", "grpc_codes")}
	if i := byID(s.Probes, id, probeIDOf); i >= 0 {
		v.Title, v.Paused = l.T("Probe {name}", "name", s.Probes[i].Name), s.Probes[i].Paused
	}
	if m := f.Get("method"); m != "" && !slices.Contains(methods, m) {
		v.Methods = append(slices.Clone(methods), m) // a method from YAML
	}
	for _, g := range s.Groups {
		gid := strconv.FormatInt(g.ID, 10)
		v.Groups = append(v.Groups, GroupChoice{Value: gid, Name: g.Name, Note: h.groupNote(l, s, g), Checked: f.Has("group", gid)})
	}
	other := grpcFields
	if v.GRPC {
		other = httpFields
	}
	for _, name := range other {
		for _, val := range f.Values[name] {
			v.Hidden = append(v.Hidden, HiddenField{name, val})
		}
	}
	v.Advanced = f.HasErr("method", "redirects", "ok", "headers", "cert_days", "domain")
	return v
}

// groupNote — «Telegram, quiet hours 23:00–08:00».
func (h *Handler) groupNote(l *i18n.Locale, s *config.Snapshot, g config.Group) string {
	var kinds []string
	for _, c := range s.Channels {
		if k := h.serviceName(c); slices.Contains(g.Channels, c.Name) && !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 0 {
		kinds = []string{l.T("no channels")}
	}
	quiet := l.T("always with sound")
	if g.QuietFrom != "" {
		quiet = l.T("quiet hours {from}–{to}", "from", g.QuietFrom, "to", g.QuietTo)
	}
	return l.List(append(kinds, quiet))
}

func (h *Handler) probeForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	s := h.Config.Get()
	f := newProbeValues()
	if id != 0 {
		if i := byID(s.Probes, id, probeIDOf); i >= 0 {
			f = probeValues(s, s.Probes[i])
		} else {
			ok = false
		}
	}
	if !ok {
		h.notFound(w, r)
		return
	}
	h.Render.Render(w, r, http.StatusOK, pageProbeForm, "admin/probes", h.probeFormView(id, f))
}

// probeSwitch redraws the form after the type changes. It saves nothing.
func (h *Handler) probeSwitch(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id, _ := strconv.ParseInt(f.Get("id"), 10, 64)
	w.Header().Set("HX-Push-Url", "false")
	h.Render.Render(w, r, http.StatusOK, pageProbeForm, "admin/probes", h.probeFormView(id, f))
}

var probeFields = map[string]label{
	"name": {"name", i18n.K("name")}, "target": {"target", i18n.K("address")}, "interval": {"interval", i18n.K("interval")},
	"timeout": {"timeout", i18n.K("timeout")}, "fail_threshold": {"fail", i18n.K("failures before down")},
	"ok_threshold": {"ok", i18n.K("successes before recovery")}, "success_codes": {"codes", i18n.K("success codes")},
	"degraded_after": {"degraded", i18n.K("slow threshold")}, "max_redirects": {"redirects", i18n.K("redirects")},
	"block": {"block", i18n.K("block")},
}

// parseProbe builds a probe from the form. base is the saved probe: fields missing from the form are taken from it.
func parseProbe(s *config.Snapshot, f *Form, base config.Probe) config.Probe {
	p := base
	p.Name, p.Type, p.Target = f.Get("name"), f.Get("type"), f.Get("target")
	if p.Type != config.ProbeGRPC {
		p.Type = config.ProbeHTTP
	}
	if p.Type == config.ProbeHTTP {
		checkLink(f, probeFields["target"])
	} else if p.Target == "" {
		f.Fail("target", "address", "Enter an address")
	} else if strings.Contains(p.Target, "://") {
		f.Fail("target", "address", "Enter an address like backup.lan:50051, without http://")
	}
	p.IntervalS = f.intField(probeFields["interval"], config.MinIntervalS, config.MaxIntervalS, 0)
	timeout, err := strconv.ParseFloat(strings.Replace(f.Get("timeout"), ",", ".", 1), 64)
	if err != nil || !(timeout >= 0.001 && timeout <= config.MaxIntervalS) {
		f.Fail("timeout", "timeout", "Enter a number of seconds, for example 5")
		timeout = 1
	}
	p.TimeoutMS = int(math.Round(timeout * 1000))
	p.FailThreshold = f.intField(probeFields["fail_threshold"], 1, 100, config.DefaultFailThreshold)
	degraded := f.intField(probeFields["degraded_after"], 1, config.MaxIntervalS*1000, 0)
	p.Notify = nil
	for _, g := range s.Groups {
		if f.Has("group", strconv.FormatInt(g.ID, 10)) {
			p.Notify = append(p.Notify, g.Name)
		}
	}

	if p.Type == config.ProbeGRPC {
		p.HTTP = nil
		p.GRPC = &config.GRPCSpec{Service: f.Get("service"), TLS: f.On("tls"), DegradedMS: degraded}
		if f.On("any_grpc") {
			p.GRPC.SuccessCodes = []string{probe.AnyCode}
		} else if p.GRPC.SuccessCodes = slices.Clone(f.Values["grpc_codes"]); len(p.GRPC.SuccessCodes) == 0 {
			f.Fail("grpc_codes", "success codes", "Select at least one code")
		}
		return p
	}

	p.OKThreshold = f.intField(probeFields["ok_threshold"], 1, 100, config.DefaultOKThreshold)
	p.GRPC = nil
	spec := config.HTTPSpec{DomainWarnDays: s.Settings.DomainWarn()}
	if base.HTTP != nil {
		spec = *base.HTTP
	}
	spec.Method = strings.ToUpper(f.Get("method"))
	if spec.Method == "" {
		spec.Method = http.MethodGet
	}
	if strings.ContainsFunc(spec.Method, func(r rune) bool { return r < 'A' || r > 'Z' }) {
		f.Fail("method", "method", "Unknown method")
	}
	spec.BodyContains, spec.DegradedMS, spec.TLSSkipVerify = f.Values.Get("body"), degraded, f.On("insecure")
	spec.SuccessCodes = joinCodes(f)
	if f.On("any_code") {
		spec.SuccessCodes = probe.AnyCode
	} else if spec.SuccessCodes == "" {
		f.Fail("codes", "success codes", "Select at least one code")
	}
	redirects := f.intField(probeFields["max_redirects"], 0, 50, config.DefaultMaxRedirects)
	spec.MaxRedirects = &redirects
	spec.CertWarnDays = f.intField(label{"cert_days", i18n.K("certificate warning period")}, 1, 365, config.DefaultCertWarnDays)
	spec.Domain = parseDomain(f)
	spec.Headers = parseHeaders(f)
	p.HTTP = &spec
	return p
}

// parseHeaders parses headers: one per line, "Name: value".
func parseHeaders(f *Form) map[string]string {
	var out map[string]string
	for line := range strings.Lines(f.Values.Get("headers")) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" || strings.ContainsFunc(name, badHeaderRune) || strings.ContainsFunc(value, unicode.IsControl) {
			// We do not put the value itself in the error: it may contain a token.
			f.Fail("headers", "headers", "Enter lines like “Name: value”")
			return nil
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = value
	}
	return out
}

func badHeaderRune(r rune) bool {
	return r >= utf8.RuneSelf || !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("!#$%&'*+-.^_`|~", r))
}

func (h *Handler) probeSave(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	f, err := h.readForm(w, r)
	if !ok || err != nil {
		h.fail(w, r, cmpErr(err, errNotFound))
		return
	}
	if f.Get("name") == "" {
		f.Fail("name", "name", "Enter a name")
	}
	_, err = h.update(r.Context(), func(s *config.Snapshot) error {
		i, base := -1, config.Probe{OKThreshold: config.DefaultOKThreshold}
		if id != 0 {
			if i = byID(s.Probes, id, probeIDOf); i < 0 {
				return errNotFound
			}
			base = s.Probes[i]
		}
		p := parseProbe(s, f, base)
		addGroup(s, f, &p)
		setBlock(s, f, &p)
		if i >= 0 && p.Block == base.Block {
			s.Probes[i] = p
		} else {
			// A new probe and a probe moved from another block go to the end of their block.
			if i >= 0 {
				s.Probes = slices.Delete(s.Probes, i, i+1)
			}
			s.Probes = append(s.Probes, p)
		}
		if !f.OK() {
			// The other errors are needed too: the user will fix everything at once.
			if err := f.addValidation(config.Validate(s), probeFields); err != nil {
				return err
			}
			return errInvalid
		}
		return nil
	})
	if err != nil && !errors.Is(err, errInvalid) {
		err = f.addValidation(err, probeFields)
		if err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if !f.OK() {
		h.invalid(w, r, pageProbeForm, "admin/probes", h.probeFormView(id, f))
		return
	}
	seeOther(w, r, "/admin/probes")
}

// addGroup adds the probe to a group whose name was entered in the form. A new group sends
// all events to all channels, it can be configured later.
func addGroup(s *config.Snapshot, f *Form, p *config.Probe) {
	if !f.On("new_group_on") {
		return
	}
	name := f.Get("new_group")
	if name == "" {
		f.Fail("new_group", "new notification group", "Enter a group name")
		return
	}
	if slices.Contains(p.Notify, name) {
		return
	}
	p.Notify = append(p.Notify, name)
	if slices.ContainsFunc(s.Groups, func(g config.Group) bool { return g.Name == name }) {
		return
	}
	g := config.Group{Name: name, Events: slices.Clone(config.Events)}
	for _, c := range s.Channels {
		g.Channels = append(g.Channels, c.Name)
	}
	s.Groups = append(s.Groups, g)
}

// errInvalid aborts saving: the errors are already recorded in the form.
var errInvalid = errors.New("the form has errors")

// probeCheck checks the values from the form, not the saved ones, and records nothing.
// Without form fields the saved probe is checked.
func (h *Handler) probeCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	f, err := h.readForm(w, r)
	if !ok || err != nil {
		h.fail(w, r, cmpErr(err, errNotFound))
		return
	}
	s := h.Config.Get()
	base := config.Probe{OKThreshold: config.DefaultOKThreshold}
	if id != 0 {
		i := byID(s.Probes, id, probeIDOf)
		if i < 0 {
			h.notFound(w, r)
			return
		}
		base = s.Probes[i]
		if f.Get("type") == "" {
			f = probeValues(s, base)
			f.l = h.loc()
		}
	}
	p := parseProbe(s, f, base)
	// The name, block and groups do not affect the check.
	p.Name, p.Block, p.Notify = "probe", "", nil
	if err := f.addValidation(config.Validate(&config.Snapshot{Settings: s.Settings, Probes: []config.Probe{p}}), probeFields); err != nil {
		h.fail(w, r, err)
		return
	}
	var c CheckView
	if f.OK() {
		c = h.check(r.Context(), p)
	} else {
		l := h.loc()
		parts := make([]string, len(f.Errors))
		for i, e := range f.Errors {
			parts[i] = upperFirst(l.T(e.Label)) + ": " + e.Msg
		}
		c.Error = l.T("The check was not started. {errors}.", "errors", l.Sentences(parts))
	}
	if isHTMX(r) {
		w.Header().Set("HX-Push-Url", "false")
		h.fragment(w, r, pageProbeForm, "check", c)
		return
	}
	v := h.probeFormView(id, f)
	v.Check = &c
	if !f.OK() {
		h.invalid(w, r, pageProbeForm, "admin/probes", v)
		return
	}
	h.Render.Render(w, r, http.StatusOK, pageProbeForm, "admin/probes", v)
}

func (h *Handler) check(ctx context.Context, p config.Probe) CheckView {
	pr, err := h.NewProber(p)
	if err != nil {
		h.Log.ErrorContext(ctx, "test check", "err", err)
		return CheckView{Error: h.loc().T("Could not start the check.")}
	}
	if c, ok := pr.(probe.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	ctx, cancel := context.WithTimeout(ctx, min(time.Duration(p.TimeoutMS)*time.Millisecond, maxCheck))
	defer cancel()
	return checkView(h.loc(), p, pr.Check(ctx))
}

// checkView describes the result: "Code 200, 1.8 s" and what it means for the status.
func checkView(l *i18n.Locale, p config.Probe, r probe.Result) CheckView {
	v := CheckView{Status: state.Up}
	var head []string
	if r.Code != "" {
		if p.Type == config.ProbeGRPC {
			head = append(head, r.Code)
			if r.OK && r.Code == config.DefaultGRPCCode {
				head = append(head, "SERVING")
			}
		} else {
			head = append(head, l.T("Code {code}", "code", r.Code))
		}
	}
	v.Head = upperFirst(l.List(append(head, public.FormatLatency(l, r.Latency))))
	limit := max(p.FailThreshold, 1)
	switch {
	case !r.OK:
		v.Status = state.Down
		v.Text = l.T("{cause}. The status changes to “Down” after {failures}.", "cause", upperFirst(alert.CauseText(l, r.Err)),
			"failures", l.N("after|{n} failure", "after|{n} failures in a row", limit, "n", l.Count(limit)))
	case r.Degraded:
		v.Status = state.Degraded
		ms := 0
		if p.HTTP != nil {
			ms = p.HTTP.DegradedMS
		} else if p.GRPC != nil {
			ms = p.GRPC.DegradedMS
		}
		v.Text = l.T("The response is correct but slower than the {ms} ms threshold. The status changes to “Slow” after {responses}.", "ms", ms,
			"responses", l.N("after|{n} such response", "after|{n} such responses in a row", limit, "n", l.Count(limit)))
	}
	return v
}

func (h *Handler) probePause(pause bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := pathID(r)
		_, err := h.update(r.Context(), func(s *config.Snapshot) error {
			i := byID(s.Probes, id, probeIDOf)
			if i < 0 {
				return errNotFound
			}
			s.Probes[i].Paused = pause
			return nil
		})
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if r.PostFormValue("back") == "probe" { // a button on the probe page in monitoring
			seeOther(w, r, fmt.Sprintf("/probes/%d", id))
			return
		}
		seeOther(w, r, fmt.Sprintf("/admin/probes/%d", id))
	}
}

func (h *Handler) probeDeletePage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	s := h.Config.Get()
	i := byID(s.Probes, id, probeIDOf)
	if i < 0 {
		h.notFound(w, r)
		return
	}
	name := s.Probes[i].Name
	l := h.loc()
	text := l.T("Its check history and incidents will be deleted too.")
	for _, sec := range s.Sections {
		if slices.ContainsFunc(sec.Cards, func(c config.Card) bool { return c.Name == name }) {
			text += " " + l.T("Card {name} will stay on the homepage.", "name", name)
			break
		}
	}
	h.confirm(w, r, "admin/probes", Confirm{Title: l.T("Delete probe {name}?", "name", name), Text: text,
		Action: fmt.Sprintf("/admin/probes/%d/delete", id), Button: l.T("Delete probe"), Back: fmt.Sprintf("/admin/probes/%d", id)})
}

func (h *Handler) probeDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	_, err := h.update(r.Context(), func(s *config.Snapshot) error {
		i := byID(s.Probes, id, probeIDOf)
		if i < 0 {
			return errNotFound
		}
		s.Probes = slices.Delete(s.Probes, i, i+1)
		return nil
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/probes")
}

// scheme returns the channel address scheme in lower case.
func scheme(raw string) string {
	u, _, ok := strings.Cut(raw, "://")
	if !ok {
		return ""
	}
	return strings.ToLower(u)
}
