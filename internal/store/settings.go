package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/HoskeOwl/ductdash/internal/config"
)

// Keys of the settings table.
const (
	keyRev             = "config_rev"
	keyTitle           = "title"
	keyTheme           = "theme"
	keyTimezone        = "timezone"
	keyLanguage        = "language"
	keyDefaultInterval = "default_interval_s"
	keyRawDays         = "retention_raw_days"
	keyHourlyDays      = "retention_hourly_days"
	keyIncidentsDays   = "retention_incidents_days"
	keyDomainCheck     = "domain_check" // off means the check is turned off
	keyDomainWarn      = "domain_warn_days"
	keyPassword        = "admin_password" // hash or passwordNone
	keyViewPassword    = "view_password"  // hash; no row means viewing without a password
)

// passwordNone is written when the password was removed in the admin panel: then DUCTDASH_ADMIN_PASSWORD
// does not bring it back at the next start.
const passwordNone = "none"

type querier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// LoadSnapshot reads all settings in a single read transaction.
func (s *Store) LoadSnapshot(ctx context.Context) (*config.Snapshot, error) {
	tx, err := s.r.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("starting to read settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return loadSnapshot(ctx, tx)
}

// IsEmpty reports that the database has no cards, sections, probes or notifications.
func (s *Store) IsEmpty(ctx context.Context) (bool, error) {
	var n int
	err := s.r.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM sections) + (SELECT count(*) FROM probes) + (SELECT count(*) FROM probe_blocks) +
		(SELECT count(*) FROM notify_channels) + (SELECT count(*) FROM notify_groups)`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking for an empty database: %w", err)
	}
	return n == 0, nil
}

// ApplySettings reads the current settings, passes them to fn and writes the result
// in the same transaction. Items with an ID are updated, those without an ID are added, those missing
// from the result are deleted. The config_rev counter is incremented. In the returned snapshot new
// items have their IDs set. The passwords do not change here: SetPassword and SetViewPassword are for that.
func (s *Store) ApplySettings(ctx context.Context, fn func(cur *config.Snapshot) (*config.Snapshot, error)) (*config.Snapshot, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting to write settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cur, err := loadSnapshot(ctx, tx)
	if err != nil {
		return nil, err
	}
	next, err := fn(cur)
	if err != nil {
		return nil, err
	}
	if err := config.Validate(next); err != nil {
		return nil, err
	}
	if err := writeSnapshot(ctx, tx, cur.Rev+1, next); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("saving settings: %w", err)
	}
	next.Rev = cur.Rev + 1
	return next, nil
}

// SetPassword writes the admin password hash; an empty hash removes the password.
func (s *Store) SetPassword(ctx context.Context, hash string) error {
	if hash == "" {
		hash = passwordNone
	}
	if _, err := s.w.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, keyPassword, hash); err != nil {
		return fmt.Errorf("saving the admin password: %w", err)
	}
	return nil
}

// SetViewPassword writes the hash of the password for viewing; an empty hash removes the password.
func (s *Store) SetViewPassword(ctx context.Context, hash string) error {
	q, args := `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, []any{keyViewPassword, hash}
	if hash == "" {
		q, args = "DELETE FROM settings WHERE key = ?", args[:1]
	}
	if _, err := s.w.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("saving the viewing password: %w", err)
	}
	return nil
}

// InitPassword writes the hash only if the password has never been set or removed.
func (s *Store) InitPassword(ctx context.Context, hash string) (bool, error) {
	res, err := s.w.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`, keyPassword, hash)
	if err != nil {
		return false, fmt.Errorf("saving the admin password: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func loadSnapshot(ctx context.Context, q querier) (*config.Snapshot, error) {
	snap := &config.Snapshot{}

	kv := map[string]string{}
	rows, err := q.QueryContext(ctx, "SELECT key, value FROM settings")
	if err != nil {
		return nil, fmt.Errorf("reading settings: %w", err)
	}
	if err := scanAll(rows, func() error {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		kv[k] = v
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading settings: %w", err)
	}
	snap.Rev, _ = strconv.ParseInt(kv[keyRev], 10, 64)
	snap.Settings = config.Settings{
		Title:    kv[keyTitle],
		Theme:    kv[keyTheme],
		Timezone: kv[keyTimezone],
		Language: kv[keyLanguage],
	}
	for key, dst := range map[string]*int{
		keyDefaultInterval: &snap.Settings.DefaultIntervalS,
		keyRawDays:         &snap.Settings.RetentionRawDays,
		keyHourlyDays:      &snap.Settings.RetentionHourlyDays,
		keyIncidentsDays:   &snap.Settings.RetentionIncidentsDays,
		keyDomainWarn:      &snap.Settings.DomainWarnDays,
	} {
		*dst, _ = strconv.Atoi(kv[key])
	}
	snap.Settings.DomainCheckOff = kv[keyDomainCheck] == "off"
	if kv[keyPassword] != passwordNone {
		snap.Settings.PasswordHash = kv[keyPassword]
	}
	snap.Settings.ViewPasswordHash = kv[keyViewPassword]

	secIdx := map[int64]int{}
	rows, err = q.QueryContext(ctx, "SELECT id, name, icon, sort FROM sections ORDER BY sort, id")
	if err != nil {
		return nil, fmt.Errorf("reading sections: %w", err)
	}
	if err := scanAll(rows, func() error {
		var sec config.Section
		if err := rows.Scan(&sec.ID, &sec.Name, &sec.Icon, &sec.Sort); err != nil {
			return err
		}
		secIdx[sec.ID] = len(snap.Sections)
		snap.Sections = append(snap.Sections, sec)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading sections: %w", err)
	}

	rows, err = q.QueryContext(ctx, `SELECT id, section_id, name, url, description, icon, color, sort
		FROM cards ORDER BY sort, id`)
	if err != nil {
		return nil, fmt.Errorf("reading cards: %w", err)
	}
	if err := scanAll(rows, func() error {
		var c config.Card
		if err := rows.Scan(&c.ID, &c.SectionID, &c.Name, &c.URL, &c.Description, &c.Icon, &c.Color, &c.Sort); err != nil {
			return err
		}
		if i, ok := secIdx[c.SectionID]; ok {
			snap.Sections[i].Cards = append(snap.Sections[i].Cards, c)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading cards: %w", err)
	}

	chanNames := map[int64]string{}
	rows, err = q.QueryContext(ctx, "SELECT id, name, type, url FROM notify_channels ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("reading notify_channels: %w", err)
	}
	if err := scanAll(rows, func() error {
		var c config.Channel
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &c.URL); err != nil {
			return err
		}
		chanNames[c.ID] = c.Name
		snap.Channels = append(snap.Channels, c)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading notify_channels: %w", err)
	}

	groupIdx := map[int64]int{}
	rows, err = q.QueryContext(ctx, `SELECT id, name, events, quiet_from, quiet_to, quiet_mode, remind_every_s
		FROM notify_groups ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("reading notify_groups: %w", err)
	}
	if err := scanAll(rows, func() error {
		var g config.Group
		var events string
		if err := rows.Scan(&g.ID, &g.Name, &events, &g.QuietFrom, &g.QuietTo, &g.QuietMode, &g.RemindEvery); err != nil {
			return err
		}
		if events != "" {
			g.Events = strings.Split(events, ",")
		}
		groupIdx[g.ID] = len(snap.Groups)
		snap.Groups = append(snap.Groups, g)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading notify_groups: %w", err)
	}

	rows, err = q.QueryContext(ctx, "SELECT group_id, channel_id FROM notify_group_channels ORDER BY group_id, sort")
	if err != nil {
		return nil, fmt.Errorf("reading notify_group_channels: %w", err)
	}
	if err := scanAll(rows, func() error {
		var gid, cid int64
		if err := rows.Scan(&gid, &cid); err != nil {
			return err
		}
		if i, ok := groupIdx[gid]; ok {
			snap.Groups[i].Channels = append(snap.Groups[i].Channels, chanNames[cid])
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading notify_group_channels: %w", err)
	}

	blockNames := map[int64]string{}
	rows, err = q.QueryContext(ctx, "SELECT id, name FROM probe_blocks ORDER BY sort, id")
	if err != nil {
		return nil, fmt.Errorf("reading probe_blocks: %w", err)
	}
	if err := scanAll(rows, func() error {
		var b config.Block
		if err := rows.Scan(&b.ID, &b.Name); err != nil {
			return err
		}
		blockNames[b.ID] = b.Name
		snap.Blocks = append(snap.Blocks, b)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading probe_blocks: %w", err)
	}

	probeIdx := map[int64]int{}
	rows, err = q.QueryContext(ctx, `SELECT id, name, type, target, interval_s, timeout_ms,
		fail_threshold, ok_threshold, paused, spec, block_id FROM probes ORDER BY sort, id`)
	if err != nil {
		return nil, fmt.Errorf("reading probes: %w", err)
	}
	if err := scanAll(rows, func() error {
		var p config.Probe
		var spec string
		var block sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Name, &p.Type, &p.Target, &p.IntervalS, &p.TimeoutMS,
			&p.FailThreshold, &p.OKThreshold, &p.Paused, &spec, &block); err != nil {
			return err
		}
		if err := decodeSpec(&p, spec); err != nil {
			return fmt.Errorf("probe %d: %w", p.ID, err)
		}
		p.Block = blockNames[block.Int64]
		probeIdx[p.ID] = len(snap.Probes)
		snap.Probes = append(snap.Probes, p)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading probes: %w", err)
	}

	groupNames := map[int64]string{}
	for _, g := range snap.Groups {
		groupNames[g.ID] = g.Name
	}
	rows, err = q.QueryContext(ctx, "SELECT probe_id, group_id FROM probe_notify_groups ORDER BY probe_id, sort")
	if err != nil {
		return nil, fmt.Errorf("reading probe_notify_groups: %w", err)
	}
	if err := scanAll(rows, func() error {
		var pid, gid int64
		if err := rows.Scan(&pid, &gid); err != nil {
			return err
		}
		if i, ok := probeIdx[pid]; ok {
			snap.Probes[i].Notify = append(snap.Probes[i].Notify, groupNames[gid])
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading probe_notify_groups: %w", err)
	}
	return snap, nil
}

func decodeSpec(p *config.Probe, spec string) error {
	switch p.Type {
	case config.ProbeHTTP:
		p.HTTP = &config.HTTPSpec{}
		return json.Unmarshal([]byte(spec), p.HTTP)
	case config.ProbeGRPC:
		p.GRPC = &config.GRPCSpec{}
		return json.Unmarshal([]byte(spec), p.GRPC)
	}
	return nil
}

func encodeSpec(p config.Probe) (string, error) {
	var v any = struct{}{}
	switch {
	case p.Type == config.ProbeHTTP && p.HTTP != nil:
		v = p.HTTP
	case p.Type == config.ProbeGRPC && p.GRPC != nil:
		v = p.GRPC
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func scanAll(rows *sql.Rows, fn func() error) error {
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := fn(); err != nil {
			return err
		}
	}
	return rows.Err()
}

// upsert updates a row by id or inserts a new one and returns its id.
func upsert(ctx context.Context, tx *sql.Tx, id int64, update, insert string, args ...any) (int64, error) {
	if id > 0 {
		res, err := tx.ExecContext(ctx, update, append(args, id)...)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return id, nil
		}
	}
	res, err := tx.ExecContext(ctx, insert, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// deleteExcept deletes from the table the rows whose id is not in keep.
func deleteExcept(ctx context.Context, tx *sql.Tx, table string, keep []int64) error {
	q := "DELETE FROM " + table
	args := make([]any, len(keep))
	if len(keep) > 0 {
		q += " WHERE id NOT IN (" + strings.TrimSuffix(strings.Repeat("?,", len(keep)), ",") + ")"
		for i, id := range keep {
			args[i] = id
		}
	}
	_, err := tx.ExecContext(ctx, q, args...)
	return err
}

func setKey(ctx context.Context, tx *sql.Tx, key, value string) error {
	var err error
	if value == "" {
		_, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", key)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	}
	if err != nil {
		return fmt.Errorf("settings %s: %w", key, err)
	}
	return nil
}

func writeSnapshot(ctx context.Context, tx *sql.Tx, rev int64, s *config.Snapshot) error {
	num := func(n int) string {
		if n == 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	domainCheck := ""
	if s.Settings.DomainCheckOff {
		domainCheck = "off"
	}
	for k, v := range map[string]string{
		keyRev:             strconv.FormatInt(rev, 10),
		keyTitle:           s.Settings.Title,
		keyTheme:           s.Settings.Theme,
		keyTimezone:        s.Settings.Timezone,
		keyLanguage:        s.Settings.Language,
		keyDefaultInterval: num(s.Settings.DefaultIntervalS),
		keyRawDays:         num(s.Settings.RetentionRawDays),
		keyHourlyDays:      num(s.Settings.RetentionHourlyDays),
		keyIncidentsDays:   num(s.Settings.RetentionIncidentsDays),
		keyDomainWarn:      num(s.Settings.DomainWarnDays),
		keyDomainCheck:     domainCheck,
	} {
		if err := setKey(ctx, tx, k, v); err != nil {
			return err
		}
	}

	// First we delete the rows that are gone, so as not to hit UNIQUE on the name.
	var secIDs, cardIDs, chanIDs, groupIDs, blockIDs, probeIDs []int64
	for _, sec := range s.Sections {
		secIDs = append(secIDs, sec.ID)
		for _, c := range sec.Cards {
			cardIDs = append(cardIDs, c.ID)
		}
	}
	for _, c := range s.Channels {
		chanIDs = append(chanIDs, c.ID)
	}
	for _, g := range s.Groups {
		groupIDs = append(groupIDs, g.ID)
	}
	for _, b := range s.Blocks {
		blockIDs = append(blockIDs, b.ID)
	}
	for _, p := range s.Probes {
		probeIDs = append(probeIDs, p.ID)
	}
	for _, d := range []struct {
		table string
		ids   []int64
	}{
		{"cards", cardIDs}, {"sections", secIDs}, {"probes", probeIDs}, {"probe_blocks", blockIDs},
		{"notify_groups", groupIDs}, {"notify_channels", chanIDs},
	} {
		if err := deleteExcept(ctx, tx, d.table, d.ids); err != nil {
			return fmt.Errorf("deleting from %s: %w", d.table, err)
		}
	}

	for i, sec := range s.Sections {
		secID, err := upsert(ctx, tx, sec.ID,
			"UPDATE sections SET name = ?, icon = ?, sort = ? WHERE id = ?",
			"INSERT INTO sections (name, icon, sort) VALUES (?, ?, ?)",
			sec.Name, sec.Icon, i)
		if err != nil {
			return fmt.Errorf("section %q: %w", sec.Name, err)
		}
		s.Sections[i].ID = secID
		for j, c := range sec.Cards {
			id, err := upsert(ctx, tx, c.ID,
				`UPDATE cards SET section_id = ?, name = ?, url = ?, description = ?, icon = ?, color = ?, sort = ? WHERE id = ?`,
				`INSERT INTO cards (section_id, name, url, description, icon, color, sort) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				secID, c.Name, c.URL, c.Description, c.Icon, c.Color, j)
			if err != nil {
				return fmt.Errorf("card %q: %w", c.Name, err)
			}
			s.Sections[i].Cards[j].ID, s.Sections[i].Cards[j].SectionID = id, secID
		}
	}

	chanByName := map[string]int64{}
	for i, c := range s.Channels {
		id, err := upsert(ctx, tx, c.ID,
			"UPDATE notify_channels SET name = ?, type = ?, url = ? WHERE id = ?",
			"INSERT INTO notify_channels (name, type, url) VALUES (?, ?, ?)",
			c.Name, c.Type, c.URL)
		if err != nil {
			// The SQLite error text does not contain values, but we deliberately do not add the URL here.
			return fmt.Errorf("channel %q: %w", c.Name, err)
		}
		chanByName[c.Name] = id
		s.Channels[i].ID = id
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM notify_group_channels"); err != nil {
		return fmt.Errorf("clearing notify_group_channels: %w", err)
	}
	groupByName := map[string]int64{}
	for gi, g := range s.Groups {
		id, err := upsert(ctx, tx, g.ID,
			`UPDATE notify_groups SET name = ?, events = ?, quiet_from = ?, quiet_to = ?, quiet_mode = ?, remind_every_s = ? WHERE id = ?`,
			`INSERT INTO notify_groups (name, events, quiet_from, quiet_to, quiet_mode, remind_every_s) VALUES (?, ?, ?, ?, ?, ?)`,
			g.Name, strings.Join(g.Events, ","), g.QuietFrom, g.QuietTo, g.QuietMode, g.RemindEvery)
		if err != nil {
			return fmt.Errorf("group %q: %w", g.Name, err)
		}
		groupByName[g.Name] = id
		s.Groups[gi].ID = id
		for i, ch := range g.Channels {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO notify_group_channels (group_id, channel_id, sort) VALUES (?, ?, ?)",
				id, chanByName[ch], i); err != nil {
				return fmt.Errorf("group %q, channel %q: %w", g.Name, ch, err)
			}
		}
	}

	blockByName := map[string]int64{}
	for i, b := range s.Blocks {
		id, err := upsert(ctx, tx, b.ID,
			"UPDATE probe_blocks SET name = ?, sort = ? WHERE id = ?",
			"INSERT INTO probe_blocks (name, sort) VALUES (?, ?)",
			b.Name, i)
		if err != nil {
			return fmt.Errorf("block %q: %w", b.Name, err)
		}
		blockByName[b.Name] = id
		s.Blocks[i].ID = id
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM probe_notify_groups"); err != nil {
		return fmt.Errorf("clearing probe_notify_groups: %w", err)
	}
	for pi, p := range s.Probes {
		spec, err := encodeSpec(p)
		if err != nil {
			return fmt.Errorf("probe %q: %w", p.Name, err)
		}
		var block any // NULL: outside blocks
		if id, ok := blockByName[p.Block]; ok {
			block = id
		}
		id, err := upsert(ctx, tx, p.ID,
			`UPDATE probes SET name = ?, type = ?, target = ?, interval_s = ?, timeout_ms = ?,
				fail_threshold = ?, ok_threshold = ?, paused = ?, spec = ?, block_id = ?, sort = ? WHERE id = ?`,
			`INSERT INTO probes (name, type, target, interval_s, timeout_ms, fail_threshold, ok_threshold, paused, spec, block_id, sort)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.Name, p.Type, p.Target, p.IntervalS, p.TimeoutMS, p.FailThreshold, p.OKThreshold, p.Paused, spec, block, pi)
		if err != nil {
			return fmt.Errorf("probe %q: %w", p.Name, err)
		}
		s.Probes[pi].ID = id
		for i, g := range p.Notify {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO probe_notify_groups (probe_id, group_id, sort) VALUES (?, ?, ?)",
				id, groupByName[g], i); err != nil {
				return fmt.Errorf("probe %q, group %q: %w", p.Name, g, err)
			}
		}
	}
	return nil
}
