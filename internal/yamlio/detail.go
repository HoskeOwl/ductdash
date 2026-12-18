package yamlio

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/HoskeOwl/ductdash/internal/config"
)

// was — «было X, станет Y».
func was(x, y string) string {
	show := func(s string) string {
		if s == "" {
			return "пусто"
		}
		return s
	}
	return "было " + show(x) + ", станет " + show(y)
}

// details собирает подробности: «Интервал: было 60 с, станет 120 с. Коды успеха: …».
type details []string

func (d *details) add(label, x, y string) {
	if x != y {
		*d = append(*d, label+": "+was(x, y))
	}
}

// note отмечает изменение без значений: они длинные или секретные.
func (d *details) note(changed bool, text string) {
	if changed {
		*d = append(*d, text)
	}
}

func (d details) String() string { return strings.Join(d, ". ") }

func sectionDetail(x, y *config.Section) string {
	switch {
	case x == nil:
		return cards(len(y.Cards))
	case y == nil:
		return "Вместе с карточками: " + strconv.Itoa(len(x.Cards))
	}
	var d details
	d.add("Иконка", x.Icon, y.Icon)
	if len(d) == 0 {
		return "Изменится порядок"
	}
	return d.String()
}

func cards(n int) string {
	if n == 0 {
		return "Без карточек"
	}
	return "Карточек: " + strconv.Itoa(n)
}

func cardDetail(x, y config.Card, moved bool) string {
	var d details
	d.add("Ссылка", x.URL, y.URL)
	d.add("Описание", x.Description, y.Description)
	d.add("Иконка", x.Icon, y.Icon)
	d.add("Цвет", x.Color, y.Color)
	d.note(moved, "Изменится порядок")
	return d.String()
}

func yes(b bool) string {
	if b {
		return "да"
	}
	return "нет"
}

func seconds(n int) string {
	if n == 0 {
		return "общий"
	}
	return strconv.Itoa(n) + " с"
}

func millis(n int) string {
	if n == 0 {
		return "выключен"
	}
	return strconv.Itoa(n) + " мс"
}

func probeDetail(x, y *config.Probe) string {
	switch {
	case x == nil:
		return map[string]string{config.ProbeHTTP: "HTTP", config.ProbeGRPC: "gRPC"}[y.Type] + ", " + y.Target
	case y == nil:
		return "Вместе с историей проверок"
	}
	var d details
	d.add("Тип", x.Type, y.Type)
	d.add("Адрес", x.Target, y.Target)
	d.add("Интервал", seconds(x.IntervalS), seconds(y.IntervalS))
	d.add("Таймаут", millis(x.TimeoutMS), millis(y.TimeoutMS))
	d.add("Неудач до сбоя", strconv.Itoa(x.FailThreshold), strconv.Itoa(y.FailThreshold))
	d.add("Успехов до восстановления", strconv.Itoa(x.OKThreshold), strconv.Itoa(y.OKThreshold))
	d.add("Пауза", yes(x.Paused), yes(y.Paused))
	d.add("Группы", strings.Join(x.Notify, ", "), strings.Join(y.Notify, ", "))
	if a, b := x.HTTP, y.HTTP; a != nil && b != nil {
		d.add("Метод", a.Method, b.Method)
		d.add("Коды успеха", a.SuccessCodes, b.SuccessCodes)
		d.add("Порог «Медленно»", millis(a.DegradedMS), millis(b.DegradedMS))
		d.note(a.BodyContains != b.BodyContains, "Другой текст в ответе")
		// В заголовках бывают токены, значения не показываем.
		d.note(!equalJSONish(a.Headers, b.Headers), "Другие заголовки")
		d.note(!equalJSONish([]any{a.MaxRedirects, a.TLSSkipVerify, a.CertWarnDays, a.Domain, a.DomainWarnDays},
			[]any{b.MaxRedirects, b.TLSSkipVerify, b.CertWarnDays, b.Domain, b.DomainWarnDays}), "Другие дополнительные настройки")
	}
	if a, b := x.GRPC, y.GRPC; a != nil && b != nil {
		d.add("Сервис", a.Service, b.Service)
		d.add("TLS", yes(a.TLS), yes(b.TLS))
		d.add("Коды успеха", strings.Join(a.SuccessCodes, ", "), strings.Join(b.SuccessCodes, ", "))
		d.add("Порог «Медленно»", millis(a.DegradedMS), millis(b.DegradedMS))
	}
	return d.String()
}

func channelDetail(x, y *config.Channel) string {
	switch {
	case x == nil:
		return config.DisplayURL(y.URL)
	case y == nil:
		return "Вместе с неотправленными сообщениями"
	}
	a, b := config.DisplayURL(x.URL), config.DisplayURL(y.URL)
	if x.URL != y.URL && a == b {
		return "Другой токен или адрес"
	}
	var d details
	d.add("Адрес", a, b)
	d.add("Тип", x.Type, y.Type)
	return d.String()
}

func quiet(g config.Group) string {
	if g.QuietFrom == "" {
		return "нет"
	}
	mode := "без звука"
	if g.QuietMode == "defer" {
		mode = "одной сводкой"
	}
	return fmt.Sprintf("%s–%s %s", g.QuietFrom, g.QuietTo, mode)
}

var eventNames = map[string]string{"down": "падение", "up": "восстановление", "degraded": "медленный ответ",
	"cert": "сертификат", "domain": "домен"}

func events(g config.Group) string {
	out := make([]string, len(g.Events))
	for i, e := range g.Events {
		out[i] = eventNames[e]
	}
	return strings.Join(out, ", ")
}

func groupDetail(x, y *config.Group) string {
	switch {
	case x == nil:
		return strings.Join(append(append([]string{}, y.Channels...), events(*y)), ". ")
	case y == nil:
		return "Вместе с историей уведомлений"
	}
	remind := func(g config.Group) string {
		if g.RemindEvery == 0 {
			return "нет"
		}
		return "каждые " + strconv.Itoa(g.RemindEvery/60) + " мин"
	}
	var d details
	d.add("Каналы", strings.Join(x.Channels, ", "), strings.Join(y.Channels, ", "))
	d.add("События", events(*x), events(*y))
	d.add("Тихие часы", quiet(*x), quiet(*y))
	d.add("Напоминания", remind(*x), remind(*y))
	return d.String()
}
