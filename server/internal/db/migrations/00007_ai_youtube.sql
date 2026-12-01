-- +goose Up
-- AI-1: YouTube summaries. Additive only: no existing table changes. AI tags
-- reuse tags/work_tags (work_tags.source = 'ai') and the job reuses jobs.
-- Rows follow their work: deleting a work removes them (ON DELETE CASCADE,
-- the same as rounds).

-- The text a summary was made from: subtitles from yt-dlp, or the work's
-- description when there are none. Kept so a new summary does not download again.
CREATE TABLE transcripts (
    id TEXT PRIMARY KEY NOT NULL,
    work_id TEXT NOT NULL UNIQUE REFERENCES works(id) ON DELETE CASCADE,
    source TEXT NOT NULL CHECK (source IN ('ytdlp', 'description')),
    lang TEXT CHECK (lang IS NULL OR length(lang) BETWEEN 1 AND 20),
    content TEXT NOT NULL CHECK (length(content) >= 1),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- The latest summary of a work: exactly three Korean lines as a JSON array.
-- input_hash identifies the input (prompt version, model, source text); a
-- request with the same input reuses the row. NULL forces the next run to
-- make a new summary ("다시 요약").
CREATE TABLE ai_summaries (
    id TEXT PRIMARY KEY NOT NULL,
    work_id TEXT NOT NULL UNIQUE REFERENCES works(id) ON DELETE CASCADE,
    summary TEXT NOT NULL CHECK (json_valid(summary) AND json_type(summary) = 'array' AND json_array_length(summary) = 3),
    source TEXT NOT NULL CHECK (source IN ('ytdlp', 'description')),
    model TEXT NOT NULL CHECK (length(model) >= 1),
    prompt_version INTEGER NOT NULL CHECK (prompt_version >= 1),
    input_hash TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- +goose Down
-- Keep stored data: refuse to drop.
SELECT raise(ABORT, 'Refusing to drop transcripts and ai_summaries');
