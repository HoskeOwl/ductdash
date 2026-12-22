package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/HoskeOwl/ductdash/internal/probe"
)

const (
	hourS = 3600
	dayS  = 24 * hourS
)

// Ratio is the share of successful checks. DEGRADED counts as a success.
type Ratio struct{ OK, Total int64 }

func (r Ratio) add(o Ratio) Ratio { return Ratio{r.OK + o.OK, r.Total + o.Total} }

// Stats holds the statistics of a single probe.
type Stats struct {
	Day, Week, Month Ratio // uptime over 24 hours, 7 and 30 days; Total = 0 means no data
	// Avg and P95 are the latency of successful checks over 24 hours; nil if there were none.
	Avg, P95 *time.Duration
	// Incidents are the failures over 30 days. Slow responses are not included.
	Incidents IncidentStats
}

// IncidentStats is the number and duration of failures. A failure that began before the period
// is counted from the start of the period, an open one up to the current moment.
type IncidentStats struct {
	Count          int
	Total, Longest time.Duration
}

// percentile95 returns the p95 position in a sorted series of n values (nearest-rank method).
func percentile95(n int64) int64 { return (n*95+99)/100 - 1 }

type hourRow struct {
	hour                int64
	total, ok, degraded int64
	lat                 []int64
}

// Rollup rolls up completed hours into results_hourly. The last two hours are recomputed:
// results are written in batches and could have been late.
func (s *Store) Rollup(ctx context.Context, now time.Time) error {
	ids, err := s.probeIDs(ctx)
	if err != nil {
		return fmt.Errorf("hourly summaries: %w", err)
	}
	end := now.Unix() / hourS * hourS
	for _, id := range ids {
		var last, first sql.NullInt64
		if err := s.r.QueryRowContext(ctx, `SELECT (SELECT max(hour) FROM results_hourly WHERE probe_id = ?),
			(SELECT min(ts) FROM results WHERE probe_id = ?)`, id, id).Scan(&last, &first); err != nil {
			return fmt.Errorf("hourly summaries: %w", err)
		}
		if !first.Valid {
			continue
		}
		from := first.Int64 / hourS * hourS
		if last.Valid {
			from = max(from, last.Int64-hourS)
		}
		// Day by day: at the first start after an upgrade the database may hold months of history.
		for ; from < end; from += dayS {
			if err := s.rollupRange(ctx, id, from, min(from+dayS, end)); err != nil {
				return fmt.Errorf("hourly summaries of probe %d: %w", id, err)
			}
		}
	}
	return nil
}

func (s *Store) rollupRange(ctx context.Context, id, from, to int64) error {
	rows, err := s.r.QueryContext(ctx, `SELECT ts, ok, degraded, latency_ms FROM results
		WHERE probe_id = ? AND ts >= ? AND ts < ? ORDER BY ts`, id, from, to)
	if err != nil {
		return err
	}
	var hours []hourRow
	if err := scanAll(rows, func() error {
		var ts, lat int64
		var ok, degraded bool
		if err := rows.Scan(&ts, &ok, &degraded, &lat); err != nil {
			return err
		}
		h := ts / hourS * hourS
		if n := len(hours); n == 0 || hours[n-1].hour != h {
			hours = append(hours, hourRow{hour: h})
		}
		r := &hours[len(hours)-1]
		r.total++
		if ok {
			r.ok++
			r.lat = append(r.lat, lat)
		}
		if degraded {
			r.degraded++
		}
		return nil
	}); err != nil || len(hours) == 0 {
		return err
	}
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, h := range hours {
		var avg, p95, top sql.NullInt64
		if n := int64(len(h.lat)); n > 0 {
			slices.Sort(h.lat)
			var sum int64
			for _, l := range h.lat {
				sum += l
			}
			avg = sql.NullInt64{Int64: (sum + n/2) / n, Valid: true}
			p95 = sql.NullInt64{Int64: h.lat[percentile95(n)], Valid: true}
			top = sql.NullInt64{Int64: h.lat[n-1], Valid: true}
		}
		// Some raw data of the hour may already be deleted: a partial recount must not spoil a finished rollup.
		if _, err := tx.ExecContext(ctx, `INSERT INTO results_hourly (probe_id, hour, total, ok, degraded, lat_avg, lat_p95, lat_max)
			SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM probes WHERE id = ?)
			ON CONFLICT (probe_id, hour) DO UPDATE SET total = excluded.total, ok = excluded.ok, degraded = excluded.degraded,
				lat_avg = excluded.lat_avg, lat_p95 = excluded.lat_p95, lat_max = excluded.lat_max
			WHERE excluded.total >= results_hourly.total`,
			id, h.hour, h.total, h.ok, h.degraded, avg, p95, top, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) probeIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.r.QueryContext(ctx, "SELECT id FROM probes ORDER BY id")
	if err != nil {
		return nil, err
	}
	var ids []int64
	err = scanAll(rows, func() error {
		var id int64
		err := rows.Scan(&id)
		ids = append(ids, id)
		return err
	})
	return ids, err
}

// ProbeStats computes the statistics of all probes: the last day from results, 7 and 30 days from rollups
// and the part of results not rolled up yet.
func (s *Store) ProbeStats(ctx context.Context, now time.Time) (map[int64]Stats, error) {
	ids, err := s.probeIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("probe statistics: %w", err)
	}
	out := make(map[int64]Stats, len(ids))
	for _, id := range ids {
		st, err := s.probeStats(ctx, id, now.Unix())
		if err != nil {
			return nil, fmt.Errorf("statistics of probe %d: %w", id, err)
		}
		out[id] = st
	}
	if err := s.incidentStats(ctx, now, out); err != nil {
		return nil, fmt.Errorf("incident statistics: %w", err)
	}
	return out, nil
}

func (s *Store) probeStats(ctx context.Context, id, now int64) (Stats, error) {
	var st Stats
	day, week, month := now-dayS, now-7*dayS, now-30*dayS

	var first sql.NullInt64
	var avg sql.NullFloat64
	if err := s.r.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(ok), 0), min(ts), avg(CASE WHEN ok THEN latency_ms END)
		FROM results WHERE probe_id = ? AND ts > ? AND ts <= ?`, id, day, now).Scan(&st.Day.Total, &st.Day.OK, &first, &avg); err != nil {
		return st, err
	}
	if avg.Valid {
		d := time.Duration(avg.Float64 * float64(time.Millisecond)).Round(time.Millisecond)
		st.Avg = &d
		var p95 int64
		if err := s.r.QueryRowContext(ctx, `SELECT latency_ms FROM results WHERE probe_id = ? AND ts > ? AND ts <= ? AND ok
			ORDER BY latency_ms LIMIT 1 OFFSET ?`, id, day, now, percentile95(st.Day.OK)).Scan(&p95); err != nil {
			return st, err
		}
		d95 := time.Duration(p95) * time.Millisecond
		st.P95 = &d95
	}
	// There is less than a day of raw data: we take the missing hours from rollups.
	rawFrom := now
	if first.Valid {
		rawFrom = first.Int64 / hourS * hourS
	}
	var early Ratio
	if err := s.r.QueryRowContext(ctx, `SELECT coalesce(sum(ok), 0), coalesce(sum(total), 0) FROM results_hourly
		WHERE probe_id = ? AND hour >= ? AND hour < ?`, id, day, rawFrom).Scan(&early.OK, &early.Total); err != nil {
		return st, err
	}
	st.Day = st.Day.add(early)

	var last sql.NullInt64
	if err := s.r.QueryRowContext(ctx, `SELECT coalesce(sum(ok), 0), coalesce(sum(total), 0),
			coalesce(sum(CASE WHEN hour >= ? THEN ok END), 0), coalesce(sum(CASE WHEN hour >= ? THEN total END), 0), max(hour)
		FROM results_hourly WHERE probe_id = ? AND hour >= ?`, week, week, id, month).
		Scan(&st.Month.OK, &st.Month.Total, &st.Week.OK, &st.Week.Total, &last); err != nil {
		return st, err
	}
	tail := month
	if last.Valid {
		tail = last.Int64 + hourS
	}
	var m, w Ratio
	if err := s.r.QueryRowContext(ctx, `SELECT coalesce(sum(ok), 0), count(*),
			coalesce(sum(CASE WHEN ts >= ? THEN ok END), 0), coalesce(sum(ts >= ?), 0)
		FROM results WHERE probe_id = ? AND ts >= ? AND ts <= ?`, week, week, id, tail, now).
		Scan(&m.OK, &m.Total, &w.OK, &w.Total); err != nil {
		return st, err
	}
	st.Month, st.Week = st.Month.add(m), st.Week.add(w)
	return st, nil
}

func (s *Store) incidentStats(ctx context.Context, now time.Time, out map[int64]Stats) error {
	since := now.Unix() - 30*dayS
	rows, err := s.r.QueryContext(ctx, `SELECT probe_id, max(started_at, ?), coalesce(ended_at, ?) FROM incidents
		WHERE kind = 'down' AND (ended_at IS NULL OR ended_at > ?)`, since, now.Unix(), since)
	if err != nil {
		return err
	}
	return scanAll(rows, func() error {
		var id, from, to int64
		if err := rows.Scan(&id, &from, &to); err != nil {
			return err
		}
		st, ok := out[id]
		if !ok {
			return nil
		}
		d := time.Duration(max(to-from, 0)) * time.Second
		st.Incidents.Count++
		st.Incidents.Total += d
		st.Incidents.Longest = max(st.Incidents.Longest, d)
		out[id] = st
		return nil
	})
}

// RecentResults returns the last n checks of each probe, oldest first.
func (s *Store) RecentResults(ctx context.Context, n int) (map[int64][]probe.Result, error) {
	ids, err := s.probeIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("recent checks: %w", err)
	}
	out := make(map[int64][]probe.Result, len(ids))
	for _, id := range ids {
		rows, err := s.r.QueryContext(ctx, `SELECT ts, ok, degraded, latency_ms, code, err FROM results
			WHERE probe_id = ? ORDER BY ts DESC LIMIT ?`, id, n)
		if err != nil {
			return nil, fmt.Errorf("recent checks: %w", err)
		}
		var rs []probe.Result
		if err := scanAll(rows, func() error {
			var ts, lat int64
			r := probe.Result{ProbeID: id}
			if err := rows.Scan(&ts, &r.OK, &r.Degraded, &lat, &r.Code, &r.Err); err != nil {
				return err
			}
			r.At, r.Latency = unix(ts), time.Duration(lat)*time.Millisecond
			rs = append(rs, r)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("recent checks: %w", err)
		}
		slices.Reverse(rs)
		out[id] = rs
	}
	return out, nil
}

// ProbeIncident is an incident for the probe page.
type ProbeIncident struct {
	Incident
	Groups []string // groups whose channels accepted the failure message
}

// ProbeIncidents returns the latest probe incidents that were ongoing after since, newest first.
func (s *Store) ProbeIncidents(ctx context.Context, probeID int64, since time.Time, limit int) ([]ProbeIncident, error) {
	// A channel may belong to two groups: one message was sent, but both are notified.
	rows, err := s.r.QueryContext(ctx, `SELECT i.id, i.kind, i.started_at, i.ended_at, i.cause, g.name
		FROM (SELECT * FROM incidents WHERE probe_id = ? AND (ended_at IS NULL OR ended_at > ?)
			ORDER BY started_at DESC, id DESC LIMIT ?) i
		LEFT JOIN notify_groups g ON EXISTS (SELECT 1 FROM notifications n JOIN notifications x
			ON x.incident_id = n.incident_id AND x.channel_id = n.channel_id AND x.kind = n.kind AND x.sent_at IS NOT NULL
			WHERE n.incident_id = i.id AND n.group_id = g.id AND n.kind IN ('down', 'degraded'))
		ORDER BY i.started_at DESC, i.id DESC, g.name`, probeID, since.Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("incidents of probe %d: %w", probeID, err)
	}
	var out []ProbeIncident
	if err := scanAll(rows, func() error {
		in := ProbeIncident{Incident: Incident{ProbeID: probeID}}
		var started int64
		var ended sql.NullInt64
		var group sql.NullString
		if err := rows.Scan(&in.ID, &in.Kind, &started, &ended, &in.Cause, &group); err != nil {
			return err
		}
		if n := len(out); n == 0 || out[n-1].ID != in.ID {
			in.StartedAt, in.EndedAt = unix(started), unixPtr(ended)
			out = append(out, in)
		}
		if group.Valid {
			last := &out[len(out)-1]
			last.Groups = append(last.Groups, group.String)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("incidents of probe %d: %w", probeID, err)
	}
	return out, nil
}
