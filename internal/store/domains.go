package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Domain is a domain registration expiry record.
type Domain struct {
	Name      string
	ExpiresAt *time.Time // nil: the date could not be found
	Source    string     // rdap or whois
	CheckedAt *time.Time // last registry request; nil: there has been no request yet
	LastError string
}

const domainsQuery = "SELECT domain, expires_at, source, checked_at, last_error FROM domains ORDER BY domain"

func scanDomains(rows *sql.Rows, err error) ([]Domain, error) {
	if err != nil {
		return nil, fmt.Errorf("reading domains: %w", err)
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
		return nil, fmt.Errorf("reading domains: %w", err)
	}
	return out, nil
}

// Domains returns domain expiry records in alphabetical order.
func (s *Store) Domains(ctx context.Context) ([]Domain, error) {
	return scanDomains(s.r.QueryContext(ctx, domainsQuery))
}

// SaveDomain writes the complete result of a domain check.
func (s *Store) SaveDomain(ctx context.Context, d Domain) error {
	if _, err := s.w.ExecContext(ctx, `INSERT INTO domains (domain, expires_at, source, checked_at, last_error) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (domain) DO UPDATE SET expires_at = excluded.expires_at, source = excluded.source,
			checked_at = excluded.checked_at, last_error = excluded.last_error`,
		d.Name, nullUnix(d.ExpiresAt), d.Source, nullUnix(d.CheckedAt), d.LastError); err != nil {
		return fmt.Errorf("saving domain %s: %w", d.Name, err)
	}
	return nil
}

// DeleteDomain deletes a domain that no probe needs anymore.
func (s *Store) DeleteDomain(ctx context.Context, name string) error {
	if _, err := s.w.ExecContext(ctx, "DELETE FROM domains WHERE domain = ?", name); err != nil {
		return fmt.Errorf("deleting domain %s: %w", name, err)
	}
	return nil
}

func nullUnix(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.Unix(), Valid: true}
}

// Expiry is the expiry of a certificate or a domain.
type Expiry struct {
	Kind      string // cert or domain
	Subject   string // probe id or domain
	ExpiresAt time.Time
	Threshold int // threshold passed, in days
}

// CertExpiry returns certificate expiry by probe id.
func (a *AlertTx) CertExpiry(ctx context.Context) (map[int64]time.Time, error) {
	rows, err := a.tx.QueryContext(ctx, "SELECT probe_id, cert_until FROM probe_state WHERE cert_until IS NOT NULL")
	if err != nil {
		return nil, fmt.Errorf("certificate expiry dates: %w", err)
	}
	out := map[int64]time.Time{}
	if err := scanAll(rows, func() error {
		var id, until int64
		err := rows.Scan(&id, &until)
		out[id] = unix(until)
		return err
	}); err != nil {
		return nil, fmt.Errorf("certificate expiry dates: %w", err)
	}
	return out, nil
}

// Domains returns domain expiry.
func (a *AlertTx) Domains(ctx context.Context) ([]Domain, error) {
	return scanDomains(a.tx.QueryContext(ctx, domainsQuery))
}

// Warned reports that the channel has already been told about this expiry: at the same or a later threshold.
func (a *AlertTx) Warned(ctx context.Context, e Expiry, channelID int64) (bool, error) {
	var ok bool
	if err := a.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM expiry_warnings
		WHERE kind = ? AND subject = ? AND expires_at = ? AND channel_id = ? AND threshold <= ?)`,
		e.Kind, e.Subject, e.ExpiresAt.Unix(), channelID, e.Threshold).Scan(&ok); err != nil {
		return false, fmt.Errorf("reading expiry warnings: %w", err)
	}
	return ok, nil
}

// MarkWarned records that a warning has been put in the channel queue.
func (a *AlertTx) MarkWarned(ctx context.Context, e Expiry, channelID int64, at time.Time) error {
	if _, err := a.exec(ctx, `INSERT INTO expiry_warnings (kind, subject, expires_at, threshold, channel_id, sent_at)
		SELECT ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM notify_channels WHERE id = ?) ON CONFLICT DO NOTHING`,
		e.Kind, e.Subject, e.ExpiresAt.Unix(), e.Threshold, channelID, at.Unix(), channelID); err != nil {
		return fmt.Errorf("saving expiry warning: %w", err)
	}
	return nil
}
