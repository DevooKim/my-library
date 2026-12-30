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

-- name: ListSeriesGroups :many
SELECT series_key FROM series_groups ORDER BY series_key;

-- name: HasSeriesGroup :one
SELECT EXISTS (SELECT 1 FROM series_groups WHERE series_key = ?);

-- name: UpsertSeriesGroup :exec
INSERT INTO series_groups (series_key, title, created_at)
VALUES (?, ?, ?)
ON CONFLICT(series_key) DO UPDATE SET title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE series_groups.title END;

-- name: DeleteSeriesGroup :exec
DELETE FROM series_groups WHERE series_key = ?;

-- name: ClearManualSeries :many
UPDATE works SET extra = json_remove(extra, '$.manualSeries')
WHERE json_extract(extra, '$.manualSeries.key') = CAST(sqlc.arg(series_key) AS TEXT) RETURNING id;

-- name: SetManualSeries :many
UPDATE works SET extra = json_set(extra, '$.manualSeries',
    json_object('key', CAST(sqlc.arg(series_key) AS TEXT), 'title', CAST(sqlc.arg(title) AS TEXT)))
WHERE removed_at IS NULL AND id IN (sqlc.slice(ids)) RETURNING id;

-- name: UpdateWorkExtra :exec
UPDATE works SET extra = ?, updated_at = ? WHERE id = ?;
