// Package config держит снапшот настроек в памяти и проверяет их.
//
// Снапшот читается из базы целиком и подменяется атомарно, поэтому хендлеры
// всегда видят согласованный набор карточек, проб и нотификаций.
package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Значения по умолчанию из spec.md.
const (
	DefaultIntervalS     = 60
	DefaultTimeoutMS     = 5000
	DefaultFailThreshold = 3
	DefaultOKThreshold   = 1
	DefaultHTTPCodes     = "200-299"
	DefaultGRPCCode      = "OK"
	DefaultMaxRedirects  = 5
	DefaultCertWarnDays  = 14
	DefaultDomainWarn    = 30
	DefaultDomain        = "off" // срок домена не проверяется, пока это не включили
	DefaultTheme         = ThemeAuto
	DefaultRawDays       = 90
	DefaultHourlyDays    = 365
	DefaultIncidentsDays = 365
)

// Темы интерфейса.
const (
	ThemeDark  = "dark"
	ThemeLight = "light"
	ThemeAuto  = "auto"
)

// Типы проб.
const (
	ProbeHTTP = "http"
	ProbeGRPC = "grpc"
)

// Snapshot — все настройки сервиса на момент чтения. Не меняется после публикации.
type Snapshot struct {
	Rev      int64
	Settings Settings
	Sections []Section
	Blocks   []Block
	Probes   []Probe // в порядке показа внутри блоков
	Channels []Channel
	Groups   []Group
}

// Settings — общие настройки из таблицы settings.
type Settings struct {
	Title            string
	Theme            string // тема по умолчанию: dark, light, auto; пусто — DefaultTheme
	Timezone         string // IANA; пусто — пояс хоста
	Language         string // код языка сайта: ru; пусто — язык по умолчанию
	DefaultIntervalS int    // 0 — DefaultIntervalS

	// Сроки хранения в днях; 0 — значение по умолчанию.
	RetentionRawDays       int
	RetentionHourlyDays    int
	RetentionIncidentsDays int

	DomainCheckOff bool // не проверять срок регистрации доменов
	DomainWarnDays int  // за сколько дней предупреждать о домене в новых пробах; 0 — DefaultDomainWarn

	// PasswordHash — хеш пароля админки (package auth); пусто — вход без пароля.
	// В YAML не попадает.
	PasswordHash string
}

func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// Interval возвращает общий интервал проб в секундах.
func (s Settings) Interval() int { return orDefault(s.DefaultIntervalS, DefaultIntervalS) }

// RawDays возвращает срок хранения проверок в днях.
func (s Settings) RawDays() int { return orDefault(s.RetentionRawDays, DefaultRawDays) }

// HourlyDays возвращает срок хранения почасовых сводок в днях.
func (s Settings) HourlyDays() int { return orDefault(s.RetentionHourlyDays, DefaultHourlyDays) }

// IncidentsDays возвращает срок хранения инцидентов и истории уведомлений в днях.
func (s Settings) IncidentsDays() int {
	return orDefault(s.RetentionIncidentsDays, DefaultIncidentsDays)
}

// DomainWarn возвращает, за сколько дней предупреждать о домене.
func (s Settings) DomainWarn() int { return orDefault(s.DomainWarnDays, DefaultDomainWarn) }

// Section — раздел главной страницы.
type Section struct {
	ID    int64
	Name  string
	Icon  string // в интерфейсе не показывается, хранится для YAML
	Sort  int
	Cards []Card
}

// Card — карточка-ссылка на главной.
type Card struct {
	ID          int64
	SectionID   int64
	Name        string
	URL         string
	Description string
	Icon        string // builtin:<имя> или card-<id>.<ext>
	Color       string // #rrggbb
	Sort        int
}

// Block — блок проб на странице мониторинга. На проверки и уведомления не влияет.
type Block struct {
	ID   int64
	Name string
}

// Probe — проба мониторинга. С карточками не связана.
type Probe struct {
	ID            int64
	Name          string
	Type          string
	Target        string
	IntervalS     int // 0 — общий интервал из настроек
	TimeoutMS     int
	FailThreshold int
	OKThreshold   int
	Paused        bool
	HTTP          *HTTPSpec // для type=http
	GRPC          *GRPCSpec // для type=grpc
	Notify        []string  // имена групп нотификаций
	Block         string    // имя блока; пусто — вне блоков
}

// HTTPSpec — поле spec для HTTP-пробы.
type HTTPSpec struct {
	Method         string            `json:"method,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	SuccessCodes   string            `json:"success_codes,omitempty"`
	BodyContains   string            `json:"body_contains,omitempty"`
	DegradedMS     int               `json:"degraded_ms,omitempty"`
	MaxRedirects   *int              `json:"max_redirects,omitempty"` // nil — DefaultMaxRedirects
	TLSSkipVerify  bool              `json:"tls_skip_verify,omitempty"`
	CertWarnDays   int               `json:"cert_warn_days,omitempty"`
	Domain         string            `json:"domain,omitempty"` // auto | example.com | off
	DomainWarnDays int               `json:"domain_warn_days,omitempty"`
}

// GRPCSpec — поле spec для gRPC-пробы.
type GRPCSpec struct {
	Service      string   `json:"service"`
	TLS          bool     `json:"tls,omitempty"`
	SuccessCodes []string `json:"success_codes,omitempty"`
	DegradedMS   int      `json:"degraded_ms,omitempty"`
}

// Channel — канал доставки: URL shoutrrr или env:ИМЯ.
type Channel struct {
	ID   int64
	Name string
	Type string
	URL  string
}

// Group — группа нотификаций.
type Group struct {
	ID          int64
	Name        string
	Channels    []string // имена каналов
	Events      []string
	QuietFrom   string // ЧЧ:ММ
	QuietTo     string
	QuietMode   string // silent | defer
	RemindEvery int    // секунды, 0 — напоминаний нет
}

// EffectiveTheme возвращает тему по умолчанию с учётом пустого значения.
func (s Settings) EffectiveTheme() string {
	if s.Theme == "" {
		return DefaultTheme
	}
	return s.Theme
}

// Location возвращает часовой пояс отображения: из настроек, иначе пояс хоста, иначе UTC.
func (s Settings) Location() *time.Location {
	if s.Timezone != "" {
		if loc, err := time.LoadLocation(s.Timezone); err == nil {
			return loc
		}
	}
	return HostLocation()
}

// HostLocation определяет пояс хоста по TZ и /etc/localtime, иначе UTC.
func HostLocation() *time.Location {
	if tz := os.Getenv("TZ"); tz != "" {
		if loc, err := time.LoadLocation(strings.TrimPrefix(tz, ":")); err == nil {
			return loc
		}
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(p, "zoneinfo/"); ok {
			if loc, err := time.LoadLocation(name); err == nil {
				return loc
			}
		}
	}
	return time.UTC
}

// CardCount считает карточки во всех разделах.
func (s *Snapshot) CardCount() int {
	n := 0
	for _, sec := range s.Sections {
		n += len(sec.Cards)
	}
	return n
}

// BlockProbes — блок и его пробы по порядку. У проб вне блоков Block нулевой.
type BlockProbes struct {
	Block
	Probes []Probe
}

// ProbesByBlock раскладывает пробы по блокам. Возвращает все блоки, даже пустые,
// а последним элементом — пробы вне блоков.
func (s *Snapshot) ProbesByBlock() []BlockProbes {
	out := make([]BlockProbes, len(s.Blocks)+1)
	idx := make(map[string]int, len(s.Blocks))
	for i, b := range s.Blocks {
		out[i].Block, idx[b.Name] = b, i
	}
	for _, p := range s.Probes {
		i, ok := idx[p.Block]
		if !ok {
			i = len(s.Blocks)
		}
		out[i].Probes = append(out[i].Probes, p)
	}
	return out
}

// Loader читает снапшот из хранилища.
type Loader interface {
	LoadSnapshot(ctx context.Context) (*Snapshot, error)
}

// Applier сохраняет настройки в одной транзакции (store.Store).
type Applier interface {
	ApplySettings(ctx context.Context, fn func(cur *Snapshot) (*Snapshot, error)) (*Snapshot, error)
}

// Holder хранит текущий снапшот и подменяет его атомарно.
type Holder struct {
	loader Loader
	cur    atomic.Pointer[Snapshot]

	mu       sync.Mutex // изменения идут по одному: подписчики видят снапшоты по порядку
	onChange []func(*Snapshot)
}

// OnChange добавляет подписчика на новые настройки. Вызывается до первого Update.
func (h *Holder) OnChange(fn func(*Snapshot)) { h.onChange = append(h.onChange, fn) }

// Update сохраняет изменение настроек, публикует новый снапшот и сообщает подписчикам.
// fn получает копию настроек из базы и может её менять. Если fn вернула ошибку или настройки
// не прошли проверку, ничего не меняется.
func (h *Holder) Update(ctx context.Context, fn func(s *Snapshot) error) (*Snapshot, error) {
	a, ok := h.loader.(Applier)
	if !ok {
		return nil, errors.New("the settings store is read-only")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	next, err := a.ApplySettings(ctx, func(cur *Snapshot) (*Snapshot, error) { return cur, fn(cur) })
	if err != nil {
		return nil, err
	}
	// Запись уже зафиксирована: закрытая вкладка не должна помешать её применить.
	if err := h.Reload(context.WithoutCancel(ctx)); err != nil {
		return nil, err
	}
	for _, f := range h.onChange {
		f(h.Get())
	}
	return next, nil
}

// NewHolder читает первый снапшот из хранилища.
func NewHolder(ctx context.Context, l Loader) (*Holder, error) {
	h := &Holder{loader: l}
	if err := h.Reload(ctx); err != nil {
		return nil, err
	}
	return h, nil
}

// Get возвращает текущий снапшот. Его нельзя менять.
func (h *Holder) Get() *Snapshot { return h.cur.Load() }

// Reload перечитывает настройки и публикует новый снапшот.
func (h *Holder) Reload(ctx context.Context) error {
	s, err := h.loader.LoadSnapshot(ctx)
	if err != nil {
		return fmt.Errorf("reading settings: %w", err)
	}
	h.cur.Store(s)
	return nil
}

// ProbeInterval возвращает интервал пробы с учётом общего интервала из настроек.
func (s *Snapshot) ProbeInterval(p Probe) time.Duration {
	sec := p.IntervalS
	if sec == 0 {
		sec = s.Settings.DefaultIntervalS
	}
	if sec == 0 {
		sec = DefaultIntervalS
	}
	return time.Duration(sec) * time.Second
}
