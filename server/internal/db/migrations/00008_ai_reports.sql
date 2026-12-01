-- +goose Up
-- AI-4: monthly and yearly reports. Additive only: no existing table changes.
-- stats_json is the SQL snapshot the report was written from (every number on
-- the card comes from it); narrative_json holds only the model's sentences.
-- A report never changes works, entries or rounds.
CREATE TABLE reports (
    id TEXT PRIMARY KEY NOT NULL,
    unit TEXT NOT NULL CHECK (unit IN ('month', 'year')),
    period_label TEXT NOT NULL UNIQUE CHECK (
        (unit = 'month' AND length(period_label) = 7 AND period_label GLOB '[0-9][0-9][0-9][0-9]-[0-1][0-9]'
            AND substr(period_label, 6, 2) BETWEEN '01' AND '12')
        OR (unit = 'year' AND length(period_label) = 4 AND period_label GLOB '[0-9][0-9][0-9][0-9]')
    ),
    stats_json TEXT NOT NULL CHECK (json_valid(stats_json) AND json_type(stats_json) = 'object'),
    narrative_json TEXT NOT NULL CHECK (json_valid(narrative_json) AND json_type(narrative_json) = 'object'),
    model TEXT NOT NULL CHECK (length(model) >= 1),
    prompt_version INTEGER NOT NULL CHECK (prompt_version >= 1),
    input_hash TEXT NOT NULL CHECK (length(input_hash) >= 1),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- +goose Down
-- Keep stored reports: refuse to drop.
SELECT raise(ABORT, 'Refusing to drop reports');
