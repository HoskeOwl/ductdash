-- Check results and the current state of probes. Time is Unix seconds in UTC.

CREATE TABLE results (
    probe_id   INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    ts         INTEGER NOT NULL,
    ok         INTEGER NOT NULL,
    degraded   INTEGER NOT NULL DEFAULT 0,
    latency_ms INTEGER NOT NULL,
    code       TEXT NOT NULL DEFAULT '',
    err        TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (probe_id, ts)
) WITHOUT ROWID;

CREATE TABLE probe_state (
    probe_id        INTEGER PRIMARY KEY REFERENCES probes(id) ON DELETE CASCADE,
    status          TEXT NOT NULL,
    since           INTEGER NOT NULL,
    fail_streak     INTEGER NOT NULL DEFAULT 0,
    ok_streak       INTEGER NOT NULL DEFAULT 0,
    slow_streak     INTEGER NOT NULL DEFAULT 0, -- consecutive slow responses, for UP → DEGRADED
    last_latency_ms INTEGER,                    -- NULL: there were no checks or the last one failed
    cert_until      INTEGER
);
