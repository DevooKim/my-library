-- +goose Up
-- MY-15: curator questions and answers, newest 40 kept. Reviews, descriptions
-- and keys are not written here; llm_calls stays metadata-only.
CREATE TABLE ai_messages (
    id INTEGER PRIMARY KEY,
    created_at TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('wishlist', 'discover')),
    prompt TEXT NOT NULL CHECK (length(prompt) BETWEEN 1 AND 300),
    state TEXT NOT NULL CHECK (state IN ('ok', 'empty', 'failed', 'disabled', 'not_configured')),
    error_kind TEXT CHECK (
        (state = 'failed') = (error_kind IS NOT NULL)
        AND (error_kind IS NULL OR error_kind IN (
            'invalid_output', 'truncated', 'refused', 'canceled', 'timeout',
            'rate_limited', 'quota', 'auth', 'bad_request', 'provider', 'network'
        ))
    ),
    message TEXT NOT NULL DEFAULT '' CHECK (length(message) <= 200),
    result_json TEXT NOT NULL CHECK (json_valid(result_json) AND json_type(result_json) = 'object')
) STRICT;

-- +goose Down
-- Keep stored messages: refuse to drop.
SELECT raise(ABORT, 'Refusing to drop ai_messages');
