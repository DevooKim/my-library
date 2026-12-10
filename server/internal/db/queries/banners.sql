-- name: GetHomeBanners :one
SELECT local_date, items_json FROM home_banners WHERE id = 1;

-- name: PutHomeBanners :exec
INSERT INTO home_banners (id, local_date, created_at, items_json) VALUES (1, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET local_date = excluded.local_date, created_at = excluded.created_at,
    items_json = excluded.items_json;

-- name: AnniversaryRounds :many
-- Works finished in an earlier year during the same calendar month (MM).
-- Prefer exact MM-DD match first, then highest rating, then newest finished_at.
SELECT w.id, CAST(r.finished_at AS TEXT) AS finished_at, CAST(COALESCE(r.rating, 0) AS INTEGER) AS rating,
    CAST(substr(r.finished_at, 6, 5) = sqlc.arg(month_day) AS INTEGER) AS exact_day
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND length(r.finished_at) >= 10
    AND substr(r.finished_at, 1, 4) < sqlc.arg(current_year)
    AND substr(r.finished_at, 6, 2) = sqlc.arg(current_month)
ORDER BY exact_day DESC,
    COALESCE(r.rating, 0) DESC,
    r.finished_at DESC,
    w.id
LIMIT 6;
