-- +goose Up
-- One row per viewing (or reading) of a work. Round 1 mirrors entries.finished_at,
-- rating and platform through the triggers below; entries stays the source of truth
-- for it. Later rounds are independent and never touch entries.
CREATE TABLE rounds (
    id TEXT PRIMARY KEY NOT NULL,
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    number INTEGER NOT NULL CHECK (number >= 1),
    finished_at TEXT,
    rating INTEGER CHECK (rating BETWEEN 1 AND 10),
    platform TEXT CHECK (platform IS NULL OR length(platform) BETWEEN 1 AND 40),
    -- Client retry key for added rounds: the same request never adds a second round.
    request_id TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (work_id, number),
    UNIQUE (work_id, request_id)
) STRICT;

-- Existing records become round 1 when they hold a finish date or rating, or are done.
-- entries is only read: no existing column or value changes.
INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, created_at, updated_at)
SELECT lower(hex(randomblob(16))), work_id, 1, finished_at, rating, platform, updated_at, updated_at
FROM entries
WHERE finished_at IS NOT NULL OR rating IS NOT NULL OR status = 'done';

-- Every writer of entries (registration, quick add, PATCH, seeds, restores) keeps
-- round 1 in the same transaction.
-- +goose StatementBegin
CREATE TRIGGER rounds_first_on_insert AFTER INSERT ON entries
WHEN NEW.finished_at IS NOT NULL OR NEW.rating IS NOT NULL OR NEW.status = 'done'
BEGIN
    INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, created_at, updated_at)
    SELECT lower(hex(randomblob(16))), NEW.work_id, 1, NEW.finished_at, NEW.rating, NEW.platform, NEW.updated_at, NEW.updated_at
    WHERE NOT EXISTS (SELECT 1 FROM rounds WHERE work_id = NEW.work_id AND number = 1);
END;
-- +goose StatementEnd

-- An existing round 1 follows the entry, nulls included, and is never deleted.
-- +goose StatementBegin
CREATE TRIGGER rounds_first_on_update AFTER UPDATE OF status, rating, finished_at, platform ON entries
WHEN NEW.status IS NOT OLD.status OR NEW.rating IS NOT OLD.rating
    OR NEW.finished_at IS NOT OLD.finished_at OR NEW.platform IS NOT OLD.platform
BEGIN
    UPDATE rounds SET finished_at = NEW.finished_at, rating = NEW.rating, platform = NEW.platform, updated_at = NEW.updated_at
    WHERE work_id = NEW.work_id AND number = 1
        AND (finished_at IS NOT NEW.finished_at OR rating IS NOT NEW.rating OR platform IS NOT NEW.platform);
    INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, created_at, updated_at)
    SELECT lower(hex(randomblob(16))), NEW.work_id, 1, NEW.finished_at, NEW.rating, NEW.platform, NEW.updated_at, NEW.updated_at
    WHERE (NEW.finished_at IS NOT NULL OR NEW.rating IS NOT NULL OR NEW.status = 'done')
        AND NOT EXISTS (SELECT 1 FROM rounds WHERE work_id = NEW.work_id AND number = 1);
END;
-- +goose StatementEnd

-- +goose Down
-- Keep recorded rounds: refuse to drop the table.
SELECT raise(ABORT, 'Refusing to drop rounds');
