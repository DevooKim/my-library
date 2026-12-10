-- +goose Up
CREATE TABLE home_banners (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    local_date TEXT NOT NULL,
    created_at TEXT NOT NULL,
    items_json TEXT NOT NULL CHECK (
        json_valid(items_json) AND json_type(items_json) = 'array'
    )
) STRICT;

-- +goose Down
-- +goose StatementBegin
SELECT raise(ABORT, 'Refusing to drop home_banners');
-- +goose StatementEnd
