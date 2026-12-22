-- Блоки проб на странице мониторинга и порядок проб. С группами нотификаций не связаны.

CREATE TABLE probe_blocks (
    id   INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    sort INTEGER NOT NULL DEFAULT 0
);

-- NULL: проба вне блоков, такие показываются после всех блоков.
ALTER TABLE probes ADD COLUMN block_id INTEGER REFERENCES probe_blocks(id) ON DELETE SET NULL;
ALTER TABLE probes ADD COLUMN sort INTEGER NOT NULL DEFAULT 0;

-- До этой версии мониторинг показывал пробы по алфавиту: с него и начинается ручной порядок.
UPDATE probes SET sort = (SELECT count(*) FROM probes p
    WHERE lower(p.name) < lower(probes.name) OR (lower(p.name) = lower(probes.name) AND p.id < probes.id));
