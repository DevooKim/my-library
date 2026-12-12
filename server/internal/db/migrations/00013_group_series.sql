-- +goose Up
ALTER TABLE settings ADD COLUMN group_series INTEGER NOT NULL DEFAULT 0 CHECK (group_series IN (0, 1));

-- +goose Down
SELECT raise(ABORT, 'Refusing to drop group_series');
