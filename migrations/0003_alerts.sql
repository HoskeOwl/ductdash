-- Инциденты, история уведомлений и очередь отправки. Время — Unix-секунды UTC.

CREATE TABLE incidents (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    probe_id   INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK (kind IN ('down', 'degraded')), -- degraded: проба отвечает, но медленно
    started_at INTEGER NOT NULL,
    ended_at   INTEGER,
    cause      TEXT NOT NULL DEFAULT ''
);

-- У пробы не больше одного открытого инцидента.
CREATE UNIQUE INDEX incidents_open ON incidents (probe_id) WHERE ended_at IS NULL;
CREATE INDEX incidents_probe ON incidents (probe_id, started_at);

CREATE TABLE notifications (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    incident_id    INTEGER NOT NULL REFERENCES incidents(id) ON DELETE CASCADE,
    group_id       INTEGER NOT NULL REFERENCES notify_groups(id) ON DELETE CASCADE,
    channel_id     INTEGER NOT NULL REFERENCES notify_channels(id) ON DELETE CASCADE,
    kind           TEXT NOT NULL,    -- down, up, degraded
    created_at     INTEGER NOT NULL,
    deferred_until INTEGER,          -- ждёт сводки в конце тихих часов
    outbox_id      INTEGER,          -- сообщение, с которым ушло событие
    sent_at        INTEGER,          -- когда канал принял сообщение
    reminded_at    INTEGER,          -- для kind = down: последнее напоминание
    UNIQUE (incident_id, kind, group_id, channel_id)
);

CREATE INDEX notifications_deferred ON notifications (deferred_until) WHERE deferred_until IS NOT NULL;
CREATE INDEX notifications_outbox ON notifications (outbox_id) WHERE outbox_id IS NOT NULL;

-- AUTOINCREMENT: на id ссылается notifications.outbox_id, повторно его выдавать нельзя.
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

-- Каналы, которые сейчас не работают. Строка появляется при неудаче и удаляется после успешной отправки.
CREATE TABLE channel_failures (
    channel_id INTEGER PRIMARY KEY REFERENCES notify_channels(id) ON DELETE CASCADE,
    since      INTEGER NOT NULL,
    last_error TEXT NOT NULL DEFAULT '',
    dropped    INTEGER NOT NULL DEFAULT 0 -- сообщений удалено: за сутки не доставлены
);

-- Пробы, которые уже лежат при обновлении: инцидент открыт, сообщения о нём не было.
INSERT INTO incidents (probe_id, kind, started_at)
SELECT probe_id, 'down', since FROM probe_state WHERE status = 'DOWN';
