-- +goose Up
-- Account settings for the single user, synced across devices. One row (id = 1);
-- when it is missing the defaults apply (library layout A, titles on hover only).
CREATE TABLE settings (
    id INTEGER PRIMARY KEY NOT NULL CHECK (id = 1),
    library_layout TEXT NOT NULL DEFAULT 'a' CHECK (library_layout IN ('a', 'b')),
    always_titles INTEGER NOT NULL DEFAULT 0 CHECK (always_titles IN (0, 1)),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT;

-- +goose Down
-- Keep stored data: refuse to drop.
SELECT raise(ABORT, 'Refusing to drop settings');
