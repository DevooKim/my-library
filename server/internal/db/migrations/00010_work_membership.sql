-- +goose Up
ALTER TABLE works ADD COLUMN removed_at TEXT;

-- +goose Down
-- +goose StatementBegin
SELECT raise(ABORT, 'Refusing to drop works.removed_at');
-- +goose StatementEnd
