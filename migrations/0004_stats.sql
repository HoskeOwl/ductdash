-- Почасовые сводки, сроки доменов и отправленные предупреждения о сроках. Время — Unix-секунды UTC.

CREATE TABLE results_hourly (
    probe_id INTEGER NOT NULL REFERENCES probes(id) ON DELETE CASCADE,
    hour     INTEGER NOT NULL, -- начало часа UTC
    total    INTEGER NOT NULL,
    ok       INTEGER NOT NULL, -- вместе с медленными
    degraded INTEGER NOT NULL,
    lat_avg  INTEGER,          -- мс, только по успешным проверкам; NULL: успешных не было
    lat_p95  INTEGER,
    lat_max  INTEGER,
    PRIMARY KEY (probe_id, hour)
) WITHOUT ROWID;

CREATE TABLE domains (
    domain     TEXT PRIMARY KEY,
    expires_at INTEGER,                  -- NULL: дату узнать не удалось
    source     TEXT NOT NULL DEFAULT '', -- rdap, whois
    checked_at INTEGER,                  -- последний запрос к реестру; NULL: запроса ещё не было
    last_error TEXT NOT NULL DEFAULT ''
) WITHOUT ROWID;

-- О каком сроке в какой канал уже написали. После продления меняется expires_at, и цикл начинается заново.
CREATE TABLE expiry_warnings (
    kind       TEXT NOT NULL CHECK (kind IN ('cert', 'domain')),
    subject    TEXT NOT NULL,    -- id пробы или домен
    expires_at INTEGER NOT NULL,
    threshold  INTEGER NOT NULL, -- порог в днях
    channel_id INTEGER NOT NULL REFERENCES notify_channels(id) ON DELETE CASCADE,
    sent_at    INTEGER NOT NULL, -- когда сообщение поставлено в очередь
    PRIMARY KEY (kind, subject, expires_at, channel_id, threshold)
) WITHOUT ROWID;
