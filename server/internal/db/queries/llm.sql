-- name: InsertLLMCall :exec
INSERT INTO llm_calls (
    created_at, prompt_name, prompt_version, profile, model, status, error_kind,
    attempts, duration_ms, input_tokens, output_tokens
) VALUES (
    sqlc.arg(created_at), sqlc.arg(prompt_name), sqlc.arg(prompt_version), sqlc.arg(profile), sqlc.arg(model),
    sqlc.arg(status), sqlc.narg(error_kind), sqlc.arg(attempts), sqlc.arg(duration_ms),
    sqlc.narg(input_tokens), sqlc.narg(output_tokens)
);

-- name: RecentLLMCalls :many
SELECT * FROM llm_calls ORDER BY id DESC LIMIT sqlc.arg(limit);
