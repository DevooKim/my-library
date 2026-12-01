-- +goose Up
CREATE TABLE works (
    id TEXT PRIMARY KEY NOT NULL,
    type TEXT NOT NULL CHECK (type IN ('movie', 'tv', 'youtube', 'book')),
    source TEXT NOT NULL CHECK (source IN ('tmdb', 'youtube', 'aladin', 'kakao', 'naver', 'manual')),
    source_id TEXT NOT NULL,
    title TEXT NOT NULL,
    original_title TEXT,
    creators TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(creators) AND json_type(creators) = 'array'),
    release_date TEXT,
    runtime_min INTEGER,
    episode_count INTEGER,
    episode_runtime INTEGER,
    duration_sec INTEGER,
    page_count INTEGER,
    description TEXT,
    url TEXT,
    poster_path TEXT,
    backdrop_path TEXT,
    thumbhash TEXT,
    dominant_color TEXT,
    extra TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(extra) AND json_type(extra) = 'object'),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (source, source_id)
) STRICT;

CREATE TABLE entries (
    id TEXT PRIMARY KEY NOT NULL,
    work_id TEXT NOT NULL UNIQUE REFERENCES works(id),
    status TEXT NOT NULL CHECK (status IN ('wishlist', 'in_progress', 'done', 'dropped')),
    rating INTEGER CHECK (rating BETWEEN 1 AND 10),
    review TEXT,
    started_at TEXT,
    finished_at TEXT,
    -- Remember the first transition even when a date was cleared by the user.
    seen_in_progress INTEGER NOT NULL DEFAULT 0 CHECK (seen_in_progress IN (0, 1)),
    seen_done INTEGER NOT NULL DEFAULT 0 CHECK (seen_done IN (0, 1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE TABLE tags (
    id TEXT PRIMARY KEY NOT NULL,
    name TEXT NOT NULL UNIQUE
) STRICT;

CREATE TABLE work_tags (
    work_id TEXT NOT NULL REFERENCES works(id),
    tag_id TEXT NOT NULL REFERENCES tags(id),
    source TEXT NOT NULL CHECK (source IN ('ai', 'user')),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (work_id, tag_id)
) STRICT;

CREATE TABLE jobs (
    id TEXT PRIMARY KEY NOT NULL,
    kind TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed', 'skipped')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    run_after TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    input_hash TEXT,
    error TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

CREATE INDEX entries_recent ON entries (updated_at DESC, work_id);
CREATE INDEX jobs_ready ON jobs (status, run_after);

-- +goose Down
-- The initial migration is intentionally irreversible: a rollback must not delete records.
SELECT raise(ABORT, 'Refusing to drop the library schema');
