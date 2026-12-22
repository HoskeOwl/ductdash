-- Probe blocks on the monitoring page and the order of probes. Not related to notification groups.

CREATE TABLE probe_blocks (
    id   INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    sort INTEGER NOT NULL DEFAULT 0
);

-- NULL: a probe outside blocks, such probes are shown after all blocks.
ALTER TABLE probes ADD COLUMN block_id INTEGER REFERENCES probe_blocks(id) ON DELETE SET NULL;
ALTER TABLE probes ADD COLUMN sort INTEGER NOT NULL DEFAULT 0;

-- Before this version monitoring showed probes alphabetically: the manual order starts from that.
UPDATE probes SET sort = (SELECT count(*) FROM probes p
    WHERE lower(p.name) < lower(probes.name) OR (lower(p.name) = lower(probes.name) AND p.id < probes.id));
