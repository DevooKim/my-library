-- name: InsertAIMessage :one
INSERT INTO ai_messages (created_at, mode, prompt, state, error_kind, message, result_json)
VALUES (
    sqlc.arg(created_at), sqlc.arg(mode), sqlc.arg(prompt), sqlc.arg(state),
    sqlc.narg(error_kind), sqlc.arg(message), sqlc.arg(result_json)
)
RETURNING id;

-- name: TrimAIMessages :exec
DELETE FROM ai_messages WHERE id NOT IN (
    SELECT id FROM ai_messages ORDER BY id DESC LIMIT 40
);

-- name: ListAIMessages :many
SELECT id, created_at, prompt, result_json
FROM ai_messages
ORDER BY id DESC
LIMIT 40;

-- name: DeleteAIMessage :exec
DELETE FROM ai_messages WHERE id = sqlc.arg(id);
