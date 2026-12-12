-- +goose Up
CREATE TABLE series_groups (
    series_key TEXT PRIMARY KEY NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- +goose Down
SELECT raise(ABORT, 'Refusing to drop series_groups');
