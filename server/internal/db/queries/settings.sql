-- name: GetSettings :one
SELECT library_layout, always_titles, group_series, updated_at FROM settings WHERE id = 1;

-- name: EnsureSettings :exec
INSERT OR IGNORE INTO settings (id) VALUES (1);

-- name: UpdateSettings :one
-- Only the given fields change; the others keep their stored values.
UPDATE settings SET
    library_layout = COALESCE(sqlc.narg(library_layout), library_layout),
    always_titles = COALESCE(sqlc.narg(always_titles), always_titles),
    group_series = COALESCE(sqlc.narg(group_series), group_series),
    updated_at = sqlc.arg(updated_at)
WHERE id = 1
RETURNING library_layout, always_titles, group_series, updated_at;
