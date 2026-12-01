-- +goose Up
-- Streaming services seen in TMDB watch/providers (data by JustWatch), keyed by
-- TMDB provider_id. logo_path is the locally stored copy (images/<sha256>.jpg);
-- logo_source is TMDB's relative logo path it was downloaded from.
CREATE TABLE watch_providers (
    id INTEGER PRIMARY KEY NOT NULL CHECK (id > 0),
    name TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    logo_source TEXT,
    logo_path TEXT,
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- Lower runs first: artwork 0, new registrations 1, backfill of existing works 2.
ALTER TABLE jobs ADD COLUMN priority INTEGER NOT NULL DEFAULT 0;
CREATE INDEX jobs_subject ON jobs (subject_id, kind);

-- +goose Down
-- Keep stored data: refuse to drop.
SELECT raise(ABORT, 'Refusing to drop watch providers');
