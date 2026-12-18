package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Domain — срок регистрации домена.
type Domain struct {
	Name      string
	ExpiresAt *time.Time // nil: дату узнать не удалось
	Source    string     // rdap или whois
	CheckedAt *time.Time // последний запрос к реестру; nil: запроса ещё не было
	LastError string
}

const domainsQuery = "SELECT domain, expires_at, source, checked_at, last_error FROM domains ORDER BY domain"

func scanDomains(rows *sql.Rows, err error) ([]Domain, error) {
	if err != nil {
		return nil, fmt.Errorf("чтение доменов: %w", err)
	}
	var out []Domain
	if err := scanAll(rows, func() error {
		var d Domain
		var expires, checked sql.NullInt64
		if err := rows.Scan(&d.Name, &expires, &d.Source, &checked, &d.LastError); err != nil {
			return err
		}
		d.ExpiresAt, d.CheckedAt = unixPtr(expires), unixPtr(checked)
		out = append(out, d)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("чтение доменов: %w", err)
	}
	return out, nil
}

// Domains возвращает сроки доменов по алфавиту.
func (s *Store) Domains(ctx context.Context) ([]Domain, error) {
	return scanDomains(s.r.QueryContext(ctx, domainsQuery))
}

// SaveDomain записывает итог проверки домена целиком.
func (s *Store) SaveDomain(ctx context.Context, d Domain) error {
	if _, err := s.w.ExecContext(ctx, `INSERT INTO domains (domain, expires_at, source, checked_at, last_error) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (domain) DO UPDATE SET expires_at = excluded.expires_at, source = excluded.source,
			checked_at = excluded.checked_at, last_error = excluded.last_error`,
		d.Name, nullUnix(d.ExpiresAt), d.Source, nullUnix(d.CheckedAt), d.LastError); err != nil {
		return fmt.Errorf("запись домена %s: %w", d.Name, err)
	}
	return nil
}

// DeleteDomain удаляет домен, который больше не нужен ни одной пробе.
func (s *Store) DeleteDomain(ctx context.Context, name string) error {
	if _, err := s.w.ExecContext(ctx, "DELETE FROM domains WHERE domain = ?", name); err != nil {
		return fmt.Errorf("удаление домена %s: %w", name, err)
	}
	return nil
}

func nullUnix(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.Unix(), Valid: true}
}

// Expiry — срок сертификата или домена.
type Expiry struct {
	Kind      string // cert или domain
	Subject   string // id пробы или домен
	ExpiresAt time.Time
	Threshold int // пройденный порог в днях
}

// CertExpiry возвращает сроки сертификатов по id проб.
func (a *AlertTx) CertExpiry(ctx context.Context) (map[int64]time.Time, error) {
	rows, err := a.tx.QueryContext(ctx, "SELECT probe_id, cert_until FROM probe_state WHERE cert_until IS NOT NULL")
	if err != nil {
		return nil, fmt.Errorf("сроки сертификатов: %w", err)
	}
	out := map[int64]time.Time{}
	if err := scanAll(rows, func() error {
		var id, until int64
		err := rows.Scan(&id, &until)
		out[id] = unix(until)
		return err
	}); err != nil {
		return nil, fmt.Errorf("сроки сертификатов: %w", err)
	}
	return out, nil
}

// Domains возвращает сроки доменов.
func (a *AlertTx) Domains(ctx context.Context) ([]Domain, error) {
	return scanDomains(a.tx.QueryContext(ctx, domainsQuery))
}

// Warned сообщает, что об этом сроке в канал уже писали: на том же или более позднем пороге.
func (a *AlertTx) Warned(ctx context.Context, e Expiry, channelID int64) (bool, error) {
	var ok bool
	if err := a.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM expiry_warnings
		WHERE kind = ? AND subject = ? AND expires_at = ? AND channel_id = ? AND threshold <= ?)`,
		e.Kind, e.Subject, e.ExpiresAt.Unix(), channelID, e.Threshold).Scan(&ok); err != nil {
		return false, fmt.Errorf("чтение предупреждений о сроках: %w", err)
	}
	return ok, nil
}

// MarkWarned запоминает, что предупреждение поставлено в очередь канала.
func (a *AlertTx) MarkWarned(ctx context.Context, e Expiry, channelID int64, at time.Time) error {
	if _, err := a.exec(ctx, `INSERT INTO expiry_warnings (kind, subject, expires_at, threshold, channel_id, sent_at)
		SELECT ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM notify_channels WHERE id = ?) ON CONFLICT DO NOTHING`,
		e.Kind, e.Subject, e.ExpiresAt.Unix(), e.Threshold, channelID, at.Unix(), channelID); err != nil {
		return fmt.Errorf("запись предупреждения о сроке: %w", err)
	}
	return nil
}
