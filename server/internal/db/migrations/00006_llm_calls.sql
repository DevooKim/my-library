-- +goose Up
-- One row per LLM call (all attempts of it). Metadata only: no prompt text,
-- input, output, key or token values. Token counts are NULL when the provider
-- does not report usage.
CREATE TABLE llm_calls (
    id INTEGER PRIMARY KEY,
    created_at TEXT NOT NULL,
    prompt_name TEXT NOT NULL,
    prompt_version INTEGER NOT NULL CHECK (prompt_version >= 1),
    profile TEXT NOT NULL CHECK (profile IN ('fast', 'batch')),
    model TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('ok', 'error')),
    error_kind TEXT CHECK ((status = 'ok') = (error_kind IS NULL)),
    attempts INTEGER NOT NULL CHECK (attempts BETWEEN 1 AND 2),
    duration_ms INTEGER NOT NULL CHECK (duration_ms >= 0),
    input_tokens INTEGER CHECK (input_tokens >= 0),
    output_tokens INTEGER CHECK (output_tokens >= 0)
) STRICT;

CREATE INDEX llm_calls_created_at ON llm_calls (created_at);

-- +goose Down
-- Keep stored data: refuse to drop.
SELECT raise(ABORT, 'Refusing to drop llm_calls');
