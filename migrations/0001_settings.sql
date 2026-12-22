-- Settings tables: dashboard, probes, notifications.

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE sections (
    id   INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    icon TEXT NOT NULL DEFAULT '',
    sort INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE cards (
    id          INTEGER PRIMARY KEY,
    section_id  INTEGER NOT NULL REFERENCES sections(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    url         TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    icon        TEXT NOT NULL DEFAULT '',
    color       TEXT NOT NULL DEFAULT '',
    sort        INTEGER NOT NULL DEFAULT 0,
    UNIQUE (section_id, name)
);

CREATE TABLE probes (
    id             INTEGER PRIMARY KEY,
    name           TEXT NOT NULL UNIQUE,
    type           TEXT NOT NULL CHECK (type IN ('http', 'grpc')),
    target         TEXT NOT NULL,
    interval_s     INTEGER NOT NULL DEFAULT 0, -- 0: the general interval from settings
    timeout_ms     INTEGER NOT NULL,
    fail_threshold INTEGER NOT NULL,
    ok_threshold   INTEGER NOT NULL,
    paused         INTEGER NOT NULL DEFAULT 0,
    spec           TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE notify_channels (
    id   INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    type TEXT NOT NULL DEFAULT '',
    url  TEXT NOT NULL
);

CREATE TABLE notify_groups (
    id             INTEGER PRIMARY KEY,
    name           TEXT NOT NULL UNIQUE,
    events         TEXT NOT NULL DEFAULT '', -- comma-separated
    quiet_from     TEXT NOT NULL DEFAULT '',
    quiet_to       TEXT NOT NULL DEFAULT '',
    quiet_mode     TEXT NOT NULL DEFAULT '',
    remind_every_s INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE probe_notify_groups (
    probe_id INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    group_id INTEGER NOT NULL REFERENCES notify_groups(id) ON DELETE CASCADE,
    sort     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (probe_id, group_id)
) WITHOUT ROWID;

CREATE TABLE notify_group_channels (
    group_id   INTEGER NOT NULL REFERENCES notify_groups(id) ON DELETE CASCADE,
    channel_id INTEGER NOT NULL REFERENCES notify_channels(id) ON DELETE CASCADE,
    sort       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (group_id, channel_id)
) WITHOUT ROWID;
