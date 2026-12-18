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

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/probe"
	"github.com/HoskeOwl/ductdash/internal/state"
	"github.com/HoskeOwl/ductdash/internal/web/public"
)

const (
	pageProbes    = "admin/probes"
	pageProbeForm = "admin/probe_form"
	// maxCheck — предел проверки из формы: общий таймаут запроса 30 с.
	maxCheck = 25 * time.Second
)

// ProbeRow — проба в списке.
type ProbeRow struct {
	ID       int64
	Name     string
	Type     string // HTTP, gRPC
	Address  string // без схемы
	Interval string
	Groups   string
	Status   state.Status
}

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

func (h *Handler) probes(w http.ResponseWriter, r *http.Request) {
	s := h.Config.Get()
	rows := make([]ProbeRow, 0, len(s.Probes))
	for _, p := range s.Probes {
		row := ProbeRow{ID: p.ID, Name: p.Name, Type: typeName(p.Type), Address: shortAddress(p.Target),
			Interval: fmt.Sprintf("%d с", int(s.ProbeInterval(p)/time.Second)), Groups: strings.Join(p.Notify, ", "), Status: state.Unknown}
		if row.Groups == "" {
			row.Groups = "—"
		}
		if v, ok := h.Tracker.Get(p.ID); ok {
			row.Status = v.Status
		}
		rows = append(rows, row)
	}
	h.Render.Render(w, r, http.StatusOK, pageProbes, "admin/probes", rows)
}

// ProbeFormView — форма пробы.
type ProbeFormView struct {
	ID       int64
	Title    string
	Paused   bool
	Form     *Form
	GRPC     bool
	Interval int // общий интервал: подсказка для пустого поля
	Methods  []string
	Codes    []string // gRPC
	Classes  []CodeClass
	CodesNow string // выбранные коды для заголовка блока
	CodesErr bool   // ошибка внутри: блок раскрыт
	Groups   []GroupChoice
	Hidden   []HiddenField // поля другого типа: не теряются при переключении
	Advanced bool          // раскрыть «Дополнительно»
	Check    *CheckView
}

// GroupChoice — группа с галочкой.
type GroupChoice struct {
	Value, Name, Note string
	Checked           bool
}

// CheckView — результат пробной проверки.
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
	return strings.Replace(strconv.FormatFloat(v, 'f', -1, 64), ".", ",", 1)
}

func orEmpty(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// newProbeValues — значения полей новой пробы.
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
	s := h.Config.Get()
	v := ProbeFormView{ID: id, Title: "Новая проба", Form: f, GRPC: f.Get("type") == config.ProbeGRPC,
		Interval: s.Settings.Interval(), Methods: methods, Codes: probe.GRPCCodeNames(), Classes: codeClasses(f), CodesNow: codesNow(f),
		CodesErr: f.HasErr("codes", "grpc_codes")}
	if i := byID(s.Probes, id, probeIDOf); i >= 0 {
		v.Title, v.Paused = "Проба "+s.Probes[i].Name, s.Probes[i].Paused
	}
	if m := f.Get("method"); m != "" && !slices.Contains(methods, m) {
		v.Methods = append(slices.Clone(methods), m) // метод из YAML
	}
	for _, g := range s.Groups {
		gid := strconv.FormatInt(g.ID, 10)
		v.Groups = append(v.Groups, GroupChoice{Value: gid, Name: g.Name, Note: h.groupNote(s, g), Checked: f.Has("group", gid)})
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

// groupNote — «Telegram, тихие часы 23:00–08:00».
func (h *Handler) groupNote(s *config.Snapshot, g config.Group) string {
	var kinds []string
	for _, c := range s.Channels {
		if k := h.serviceName(c); slices.Contains(g.Channels, c.Name) && !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 0 {
		kinds = []string{"без каналов"}
	}
	note := strings.Join(kinds, ", ")
	if g.QuietFrom == "" {
		return note + ", со звуком всегда"
	}
	return note + ", тихие часы " + g.QuietFrom + "–" + g.QuietTo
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

// probeSwitch перерисовывает форму после смены типа. Ничего не сохраняет.
func (h *Handler) probeSwitch(w http.ResponseWriter, r *http.Request) {
	f, err := readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id, _ := strconv.ParseInt(f.Get("id"), 10, 64)
	w.Header().Set("HX-Push-Url", "false")
	h.Render.Render(w, r, http.StatusOK, pageProbeForm, "admin/probes", h.probeFormView(id, f))
}

var probeFields = map[string]label{
	"name": {"name", "название"}, "target": {"target", "адрес"}, "interval": {"interval", "интервал"},
	"timeout": {"timeout", "таймаут"}, "fail_threshold": {"fail", "неудач до сбоя"},
	"ok_threshold": {"ok", "успехов до восстановления"}, "success_codes": {"codes", "коды успеха"},
	"degraded_after": {"degraded", "порог «Медленно»"}, "max_redirects": {"redirects", "редиректы"},
}

// parseProbe собирает пробу из формы. base — сохранённая проба: поля, которых нет в форме, берутся из неё.
func parseProbe(s *config.Snapshot, f *Form, base config.Probe) config.Probe {
	p := base
	p.Name, p.Type, p.Target = f.Get("name"), f.Get("type"), f.Get("target")
	if p.Type != config.ProbeGRPC {
		p.Type = config.ProbeHTTP
	}
	if p.Type == config.ProbeHTTP {
		checkLink(f, probeFields["target"])
	} else if p.Target == "" {
		f.Fail("target", "адрес", "Введите адрес")
	} else if strings.Contains(p.Target, "://") {
		f.Fail("target", "адрес", "Нужен адрес вида backup.lan:50051, без http://")
	}
	p.IntervalS = f.intField(probeFields["interval"], config.MinIntervalS, config.MaxIntervalS, 0)
	timeout, err := strconv.ParseFloat(strings.Replace(f.Get("timeout"), ",", ".", 1), 64)
	if err != nil || !(timeout >= 0.001 && timeout <= config.MaxIntervalS) {
		f.Fail("timeout", "таймаут", "Нужно число секунд, например 5")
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
			f.Fail("grpc_codes", "коды успеха", "Отметьте хотя бы один код")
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
		f.Fail("method", "метод", "Неизвестный метод")
	}
	spec.BodyContains, spec.DegradedMS, spec.TLSSkipVerify = f.Values.Get("body"), degraded, f.On("insecure")
	spec.SuccessCodes = joinCodes(f)
	if f.On("any_code") {
		spec.SuccessCodes = probe.AnyCode
	} else if spec.SuccessCodes == "" {
		f.Fail("codes", "коды успеха", "Отметьте хотя бы один код")
	}
	redirects := f.intField(probeFields["max_redirects"], 0, 50, config.DefaultMaxRedirects)
	spec.MaxRedirects = &redirects
	spec.CertWarnDays = f.intField(label{"cert_days", "срок сертификата"}, 1, 365, config.DefaultCertWarnDays)
	spec.Domain = parseDomain(f)
	spec.Headers = parseHeaders(f)
	p.HTTP = &spec
	return p
}

// parseHeaders разбирает заголовки: по одному в строке, «Имя: значение».
func parseHeaders(f *Form) map[string]string {
	var out map[string]string
	for line := range strings.Lines(f.Values.Get("headers")) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" || strings.ContainsFunc(name, badHeaderRune) || strings.ContainsFunc(value, unicode.IsControl) {
			// Само значение в ошибку не пишем: там бывает токен.
			f.Fail("headers", "заголовки", "Нужны строки вида «Имя: значение»")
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
	f, err := readForm(w, r)
	if !ok || err != nil {
		h.fail(w, r, cmpErr(err, errNotFound))
		return
	}
	if f.Get("name") == "" {
		f.Fail("name", "название", "Введите название")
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
		if i < 0 {
			s.Probes = append(s.Probes, p)
		} else {
			s.Probes[i] = p
		}
		if !f.OK() {
			// Остальные ошибки тоже нужны: пользователь исправит всё за один раз.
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

// addGroup добавляет пробу в группу, название которой ввели в форме. Новая группа пишет
// во все каналы обо всех событиях, настроить её можно потом.
func addGroup(s *config.Snapshot, f *Form, p *config.Probe) {
	name := f.Get("new_group")
	if name == "" || slices.Contains(p.Notify, name) {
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

// errInvalid прерывает сохранение: ошибки уже записаны в форму.
var errInvalid = errors.New("форма заполнена неверно")

// probeCheck проверяет значения из формы, а не сохранённые, и ничего не записывает.
// Без полей формы проверяется сохранённая проба.
func (h *Handler) probeCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	f, err := readForm(w, r)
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
		}
	}
	p := parseProbe(s, f, base)
	// Название и группы на проверку не влияют.
	p.Name, p.Notify = "проба", nil
	if err := f.addValidation(config.Validate(&config.Snapshot{Settings: s.Settings, Probes: []config.Probe{p}}), probeFields); err != nil {
		h.fail(w, r, err)
		return
	}
	var c CheckView
	if f.OK() {
		c = h.check(r.Context(), p)
	} else {
		parts := make([]string, len(f.Errors))
		for i, e := range f.Errors {
			parts[i] = upperFirst(e.Label) + ": " + e.Msg
		}
		c.Error = "Проверка не запущена. " + strings.Join(parts, ". ") + "."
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
		h.Log.ErrorContext(ctx, "пробная проверка", "err", err)
		return CheckView{Error: "Проверку не удалось запустить."}
	}
	if c, ok := pr.(probe.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	ctx, cancel := context.WithTimeout(ctx, min(time.Duration(p.TimeoutMS)*time.Millisecond, maxCheck))
	defer cancel()
	return checkView(p, pr.Check(ctx))
}

// checkView описывает результат: «Код 200, 1,8 с» и что он значит для статуса.
func checkView(p config.Probe, r probe.Result) CheckView {
	v := CheckView{Status: state.Up}
	var head []string
	if r.Code != "" {
		if p.Type == config.ProbeGRPC {
			head = append(head, r.Code)
			if r.OK && r.Code == config.DefaultGRPCCode {
				head = append(head, "SERVING")
			}
		} else {
			head = append(head, "Код "+r.Code)
		}
	}
	v.Head = upperFirst(strings.Join(append(head, public.FormatLatency(r.Latency)), ", "))
	switch {
	case !r.OK:
		v.Status = state.Down
		v.Text = upperFirst(r.Err) + ". " + after(p.FailThreshold, "такой неудачи", "таких неудач") + " статус сменится на «Недоступен»."
	case r.Degraded:
		v.Status = state.Degraded
		ms := 0
		if p.HTTP != nil {
			ms = p.HTTP.DegradedMS
		} else if p.GRPC != nil {
			ms = p.GRPC.DegradedMS
		}
		v.Text = fmt.Sprintf("Ответ верный, но медленнее порога %d мс. %s статус сменится на «Медленно».", ms,
			after(p.FailThreshold, "такого ответа", "таких ответов"))
	}
	return v
}

// after — «После трёх таких ответов подряд».
func after(n int, one, many string) string {
	if n <= 1 {
		return "После " + one
	}
	num := strconv.Itoa(n)
	if words := []string{"двух", "трёх", "четырёх", "пяти"}; n-2 < len(words) {
		num = words[n-2]
	}
	return "После " + num + " " + many + " подряд"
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
		if r.PostFormValue("back") == "probe" { // кнопка на странице пробы в мониторинге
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
	text := "История проверок и инциденты тоже удалятся."
	for _, sec := range s.Sections {
		if slices.ContainsFunc(sec.Cards, func(c config.Card) bool { return c.Name == name }) {
			text += " Карточка " + name + " останется на главной."
			break
		}
	}
	h.confirm(w, r, "admin/probes", Confirm{Title: "Удалить пробу " + name + "?", Text: text,
		Action: fmt.Sprintf("/admin/probes/%d/delete", id), Button: "Удалить пробу", Back: fmt.Sprintf("/admin/probes/%d", id)})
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

// scheme возвращает схему адреса канала в нижнем регистре.
func scheme(raw string) string {
	u, _, ok := strings.Cut(raw, "://")
	if !ok {
		return ""
	}
	return strings.ToLower(u)
}
