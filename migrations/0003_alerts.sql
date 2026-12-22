-- Incidents, notification history and the send queue. Time is Unix seconds in UTC.

CREATE TABLE incidents (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    probe_id   INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('down', 'degraded')), -- degraded: the probe responds, but slowly
    started_at INTEGER NOT NULL,
    ended_at   INTEGER,
    cause      TEXT NOT NULL DEFAULT ''
);

-- A probe has at most one open incident.
CREATE UNIQUE INDEX incidents_open ON incidents (probe_id) WHERE ended_at IS NULL;
CREATE INDEX incidents_probe ON incidents (probe_id, started_at);

CREATE TABLE notifications (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    incident_id    INTEGER NOT NULL REFERENCES incidents(id) ON DELETE CASCADE,
    group_id       INTEGER NOT NULL REFERENCES notify_groups(id) ON DELETE CASCADE,
    channel_id     INTEGER NOT NULL REFERENCES notify_channels(id) ON DELETE CASCADE,
    kind           TEXT NOT NULL,    -- down, up, degraded
    created_at     INTEGER NOT NULL,
    deferred_until INTEGER,          -- waiting for the digest at the end of quiet hours
    outbox_id      INTEGER,          -- the message the event was sent with
    sent_at        INTEGER,          -- when the channel accepted the message
    reminded_at    INTEGER,          -- for kind = down: the last reminder
    UNIQUE (incident_id, kind, group_id, channel_id)
);

CREATE INDEX notifications_deferred ON notifications (deferred_until) WHERE deferred_until IS NOT NULL;
CREATE INDEX notifications_outbox ON notifications (outbox_id) WHERE outbox_id IS NOT NULL;

-- AUTOINCREMENT: notifications.outbox_id refers to the id, so it must not be issued again.
CREATE TABLE outbox (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    channel_id INTEGER NOT NULL REFERENCES notify_channels(id) ON DELETE CASCADE,
    group_id   INTEGER REFERENCES notify_groups(id) ON DELETE SET NULL,
    payload    TEXT NOT NULL, -- JSON notify.Message
    created_at INTEGER NOT NULL,
    attempts   INTEGER NOT NULL DEFAULT 0,
    next_at    INTEGER NOT NULL,
    last_error TEXT NOT NULL DEFAULT ''
);

CREATE INDEX outbox_channel ON outbox (channel_id, id);

-- Channels that do not work now. A row appears on a failure and is deleted after a successful send.
CREATE TABLE channel_failures (
    channel_id INTEGER PRIMARY KEY REFERENCES notify_channels(id) ON DELETE CASCADE,
    since      INTEGER NOT NULL,
    last_error TEXT NOT NULL DEFAULT '',
    dropped    INTEGER NOT NULL DEFAULT 0 -- messages dropped: not delivered within a day
);

-- Probes that are already down at the time of the upgrade: the incident is open, there was no message about it.
INSERT INTO incidents (probe_id, kind, started_at)
SELECT probe_id, 'down', since FROM probe_state WHERE status = 'DOWN';
