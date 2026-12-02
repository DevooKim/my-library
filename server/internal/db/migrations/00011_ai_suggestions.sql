-- +goose Up
CREATE TABLE ai_suggestions (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    local_date TEXT NOT NULL,
    created_at TEXT NOT NULL,
    suggestions_json TEXT NOT NULL CHECK (
        json_valid(suggestions_json) AND json_type(suggestions_json) = 'array'
        AND json_array_length(suggestions_json) = 3
    )
);

-- +goose Down
-- +goose StatementBegin
SELECT raise(ABORT, 'Refusing to drop ai_suggestions');
-- +goose StatementEnd
