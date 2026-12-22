package alert

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/domains"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/store"
)

// domainSteps — пороги в днях после первого, который задан в настройках.
var domainSteps = []int{14, 7, 1}

// DaysLeft — сколько дней осталось, неполный день считается целым. 0 — срок вышел.
func DaysLeft(until, now time.Time) int {
	const day = 24 * time.Hour
	return int(max((until.Sub(now)+day-1)/day, 0))
}

// crossed возвращает самый поздний пройденный порог: за 5 дней до срока это 7, а не 30 и 14.
func crossed(until, now time.Time, first int) (threshold int, ok bool) {
	left := DaysLeft(until, now)
	if left > first {
		return 0, false
	}
	threshold = first
	for _, s := range domainSteps {
		if s < threshold && left <= s {
			threshold = s
		}
	}
	return threshold, true
}

// expiry предупреждает о сроках сертификатов и доменов. О каждом пороге в канал уходит одно сообщение.
func (e *Engine) expiry(ctx context.Context, tx *store.AlertTx, snap *config.Snapshot, now time.Time) error {
	loc := snap.Settings.Location()
	certs, err := tx.CertExpiry(ctx)
	if err != nil {
		return err
	}
	for _, p := range snap.Probes {
		until, ok := certs[p.ID]
		if !ok || p.Paused || p.HTTP == nil || DaysLeft(until, now) > CertWarnDays(p) {
			continue
		}
		// У сертификата порог один. Ноль в ключе: смена настройки не повторит сообщение.
		x := store.Expiry{Kind: notify.KindCert, Subject: strconv.FormatInt(p.ID, 10), ExpiresAt: until}
		if err := e.warn(ctx, tx, snap, x, e.subscribers(snap, p, notify.KindCert), certText(e.o.Locale(), p.Name, until, now, loc), now); err != nil {
			return err
		}
	}

	if snap.Settings.DomainCheckOff {
		return nil
	}
	list, err := tx.Domains(ctx)
	if err != nil {
		return err
	}
	for _, d := range list {
		if d.ExpiresAt == nil {
			continue
		}
		first := 0
		var names []string
		var to []recipient
		for _, p := range snap.Probes {
			if name, ok := domains.ForProbe(p); !ok || name != d.Name {
				continue
			}
			first = max(first, domains.WarnDays(p, snap.Settings))
			names = append(names, p.Name)
			to = append(to, e.subscribers(snap, p, notify.KindDomain)...)
		}
		threshold, ok := crossed(*d.ExpiresAt, now, first)
		if !ok {
			continue
		}
		// Ключ — дата без времени: RDAP и WHOIS пишут время по-разному.
		x := store.Expiry{Kind: notify.KindDomain, Subject: d.Name, ExpiresAt: d.ExpiresAt.Truncate(24 * time.Hour), Threshold: threshold}
		if err := e.warn(ctx, tx, snap, x, to, domainText(e.o.Locale(), d.Name, names, *d.ExpiresAt, now, loc), now); err != nil {
			return err
		}
	}
	return nil
}

// CertWarnDays возвращает, за сколько дней предупреждать о сертификате пробы.
func CertWarnDays(p config.Probe) int {
	if p.HTTP != nil && p.HTTP.CertWarnDays > 0 {
		return p.HTTP.CertWarnDays
	}
	return config.DefaultCertWarnDays
}

// warn ставит предупреждение в очередь каждого канала один раз. Группа в режиме defer ждёт конца
// тихих часов: срок измеряется днями, поэтому сообщение просто уходит при первой проверке после них.
func (e *Engine) warn(ctx context.Context, tx *store.AlertTx, snap *config.Snapshot, x store.Expiry, to []recipient, m notify.Message, now time.Time) error {
	loc := snap.Settings.Location()
	// Сначала группы со звуком: канал может стоять в нескольких.
	quiet := func(r recipient) int {
		if _, q := quietUntil(r.group, now, loc); q {
			return 1
		}
		return 0
	}
	to = slices.Clone(to)
	slices.SortStableFunc(to, func(a, b recipient) int { return quiet(a) - quiet(b) })
	for _, r := range to {
		if quiet(r) == 1 && r.group.QuietMode == modeDefer {
			continue
		}
		done, err := tx.Warned(ctx, x, r.channelID)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		if err := tx.MarkWarned(ctx, x, r.channelID, now); err != nil {
			return err
		}
		if err := tx.Enqueue(ctx, store.Target{GroupID: r.group.ID, ChannelID: r.channelID}, m, now); err != nil {
			return err
		}
	}
	return nil
}

// dateYear — «17 Dec 2026».
func dateYear(l *i18n.Locale, t time.Time) string {
	return l.T("{date} {year}", "date", l.ShortDay(t), "year", t.Year())
}

func certText(l *i18n.Locale, name string, until, now time.Time, loc *time.Location) notify.Message {
	title := l.T("Certificate for {name} has expired", "name", name)
	if until.After(now) {
		title = l.N("Certificate for {name} expires in {n} day", "Certificate for {name} expires in {n} days", DaysLeft(until, now), "name", name)
	}
	at := until.In(loc)
	return notify.Message{Kind: notify.KindCert, Title: title,
		Text: l.T("Valid until {date}.", "date", dateYear(l, at)+" "+at.Format("15:04"))}
}

func domainText(l *i18n.Locale, domain string, probes []string, until, now time.Time, loc *time.Location) notify.Message {
	title := l.T("Domain {domain} has expired", "domain", domain)
	if until.After(now) {
		title = l.N("Domain {domain} expires in {n} day", "Domain {domain} expires in {n} days", DaysLeft(until, now), "domain", domain)
	}
	m := notify.Message{Kind: notify.KindDomain, Title: title}
	date := dateYear(l, until.In(loc))
	if len(probes) == 1 {
		m.Text = l.T("Registered until {date}. Probe: {name}.", "date", date, "name", probes[0])
	} else {
		m.Text = l.T("Registered until {date}. Probes: {names}.", "date", date, "names", l.List(probes))
	}
	return m
}
