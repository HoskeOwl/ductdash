package alert

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// samples has one message of each kind.
func samples(l *i18n.Locale) []notify.Message {
	end := day.Add(200 * time.Minute)
	down := store.Incident{ID: 1, Kind: store.IncidentDown, StartedAt: day, Cause: "code 502 is not a success code"}
	noCause := store.Incident{ID: 2, Kind: store.IncidentDown, StartedAt: day}
	slow := store.Incident{ID: 3, Kind: store.IncidentDegraded, StartedAt: day, Cause: "Response time 1.9 s"}
	downEnd, slowEnd := down, slow
	downEnd.ID, downEnd.EndedAt, slowEnd.ID, slowEnd.EndedAt = 4, &end, 5, &end
	var events []store.DeferredEvent
	for _, in := range []store.Incident{down, noCause, slow, downEnd, slowEnd} {
		events = append(events, store.DeferredEvent{ProbeName: "nas", Incident: in})
	}
	for i := range maxDigestLines {
		in := downEnd
		in.ID = int64(100 + i)
		events = append(events, store.DeferredEvent{ProbeName: "nas", Incident: in})
	}
	return []notify.Message{
		downText(l, "nas", down, time.UTC),
		downText(l, "nas", noCause, time.UTC),
		degradedText(l, "nas", slow, time.UTC),
		upText(l, "nas", down, end, false, time.UTC),
		upText(l, "nas", down, day.Add(30*time.Hour), true, time.UTC),
		upText(l, "nas", slow, end, false, time.UTC),
		reminderText(l, "nas", down, end, time.UTC),
		digestText(l, events, end, time.UTC),
		certText(l, "nas", day.Add(12*24*time.Hour), day, time.UTC),
		certText(l, "nas", day, day, time.UTC),
		domainText(l, "nas.lan", []string{"nas"}, day.Add(24*time.Hour), day, time.UTC),
		domainText(l, "nas.lan", []string{"nas", "tv"}, day, day, time.UTC),
	}
}

func TestMessagesInRussian(t *testing.T) {
	want := []string{
		"nas не работает|С 17 дек 12:00. Причина: код 502 не входит в коды успеха.",
		"nas не работает|С 17 дек 12:00.",
		"nas медленно отвечает|С 17 дек 12:00. Время ответа 1,9 с.",
		"nas снова работает|Простой 3 ч 20 мин: 17 дек 12:00 – 15:20.",
		"nas снова работает, но отвечает медленно|Простой 1 д 6 ч: 17 дек 12:00 – 18 дек 18:00.",
		"nas снова отвечает нормально|Медленные ответы 3 ч 20 мин: 17 дек 12:00 – 15:20.",
		"nas всё ещё не работает, 3 ч 20 мин|С 17 дек 12:00. Причина: код 502 не входит в коды успеха.",
		"Сводка за тихие часы|nas не работает 3 ч 20 мин, с 17 дек 12:00. Причина: код 502 не входит в коды успеха.",
		"Сертификат nas истекает через 12 дней|Действителен до 29 дек 2026 12:00.",
		"Сертификат nas истёк|Действителен до 17 дек 2026 12:00.",
		"Регистрация домена nas.lan истекает через 1 день|Зарегистрирован до 18 дек 2026. Проба: nas.",
		"Регистрация домена nas.lan истекла|Зарегистрирован до 17 дек 2026. Пробы: nas, tv.",
	}
	for i, m := range samples(i18n.Builtin().Pick("ru")) {
		text, _, _ := strings.Cut(m.Text, "\n")
		if got := m.Title + "|" + text; got != want[i] {
			t.Errorf("получено %q, нужно %q", got, want[i])
		}
	}
}

// No language has leftover English words or unfilled placeholders.
func TestMessagesInEveryLanguage(t *testing.T) {
	leftover := regexp.MustCompile(`\{[a-z]+\}|\b(?:Since|Cause:|down|slow|Downtime|Valid|Registered|Certificate for|success code|more)(?:\W|$)`)
	c := i18n.Builtin()
	for _, o := range c.Options() {
		if o.Code == i18n.Default {
			continue
		}
		for _, m := range samples(c.Pick(o.Code)) {
			if s := leftover.FindString(m.Title + " " + m.Text); s != "" {
				t.Errorf("%s: %q в %q %q", o.Code, s, m.Title, m.Text)
			}
		}
	}
}

// The language is taken at the moment of the event: a change in the settings applies to the next message.
func TestLanguageSwitch(t *testing.T) {
	r := newRig(t, day, group("a"))
	c := i18n.Builtin()
	r.e.o.Locale = func() *i18n.Locale { return c.Pick(r.snap.Settings.Language) }
	r.feed("offf")
	r.want("упал", down)
	r.snap.Settings.Language = "ru"
	r.feed("o")
	if m := r.want("поднялся", "tg|up|nas снова работает"); !strings.HasPrefix(m[0].Text, "Простой ") {
		t.Errorf("текст %q", m[0].Text)
	}
}
