-- Hourly rollups, domain expiry and the expiry warnings already sent. Time is Unix seconds in UTC.

CREATE TABLE results_hourly (
    probe_id INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    hour     INTEGER NOT NULL, -- start of the hour in UTC
    total    INTEGER NOT NULL,
    ok       INTEGER NOT NULL, -- including slow ones
    degraded INTEGER NOT NULL,
    lat_avg  INTEGER,          -- ms, successful checks only; NULL: there were none
    lat_p95  INTEGER,
    lat_max  INTEGER,
    PRIMARY KEY (probe_id, hour)
) WITHOUT ROWID;

CREATE TABLE domains (
    domain     TEXT PRIMARY KEY,
    expires_at INTEGER,                  -- NULL: the date could not be found
    source     TEXT NOT NULL DEFAULT '', -- rdap, whois
    checked_at INTEGER,                  -- last registry request; NULL: there has been no request yet
    last_error TEXT NOT NULL DEFAULT ''
) WITHOUT ROWID;

-- Which channel has been told about which expiry. After a renewal expires_at changes and the cycle starts again.
CREATE TABLE expiry_warnings (
    kind       TEXT NOT NULL CHECK (kind IN ('cert', 'domain')),
    subject    TEXT NOT NULL,    -- probe id or domain
    expires_at INTEGER NOT NULL,
    threshold  INTEGER NOT NULL, -- threshold in days
    channel_id INTEGER NOT NULL REFERENCES notify_channels(id) ON DELETE CASCADE,
    sent_at    INTEGER NOT NULL, -- when the message was queued
    PRIMARY KEY (kind, subject, expires_at, channel_id, threshold)
) WITHOUT ROWID;
