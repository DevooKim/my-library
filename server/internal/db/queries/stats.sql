-- Statistics read rounds only (one row = one viewing of a work), joined 1:1 to works.
-- entries is never read: round 1 already mirrors it. The period is half-open:
-- from_date <= finished_at < to_date, compared as YYYY-MM-DD strings. Rounds without
-- finished_at belong to no period.

-- name: StatsByType :many
-- Time is summed only from known values (seconds); books count pages instead.
-- Zero or missing metadata is unknown, never estimated. TV needs both episode fields.
SELECT w.type,
    CAST(COUNT(*) AS INTEGER) AS rounds,
    CAST(COUNT(DISTINCT r.work_id) AS INTEGER) AS works,
    CAST(COALESCE(SUM(CASE
        WHEN w.type = 'movie' AND COALESCE(w.runtime_min, 0) > 0 THEN w.runtime_min * 60
        WHEN w.type = 'tv' AND COALESCE(w.episode_count, 0) > 0 AND COALESCE(w.episode_runtime, 0) > 0 THEN w.episode_count * w.episode_runtime * 60
        WHEN w.type = 'youtube' AND COALESCE(w.duration_sec, 0) > 0 THEN w.duration_sec
    END), 0) AS INTEGER) AS time_sec,
    CAST(COUNT(*) FILTER (WHERE
        (w.type = 'movie' AND COALESCE(w.runtime_min, 0) <= 0)
        OR (w.type = 'tv' AND (COALESCE(w.episode_count, 0) <= 0 OR COALESCE(w.episode_runtime, 0) <= 0))
        OR (w.type = 'youtube' AND COALESCE(w.duration_sec, 0) <= 0)
    ) AS INTEGER) AS time_unknown,
    CAST(COALESCE(SUM(CASE WHEN w.type = 'book' AND COALESCE(w.page_count, 0) > 0 THEN w.page_count END), 0) AS INTEGER) AS pages,
    CAST(COUNT(*) FILTER (WHERE w.type = 'book' AND COALESCE(w.page_count, 0) <= 0) AS INTEGER) AS pages_unknown
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
GROUP BY w.type;

-- name: StatsByDay :many
SELECT CAST(substr(r.finished_at, 1, 10) AS TEXT) AS bucket, CAST(COUNT(*) AS INTEGER) AS rounds
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
GROUP BY bucket ORDER BY bucket;

-- name: StatsByMonth :many
SELECT CAST(substr(r.finished_at, 1, 7) AS TEXT) AS bucket, CAST(COUNT(*) AS INTEGER) AS rounds
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
GROUP BY bucket ORDER BY bucket;

-- name: StatsByRating :many
-- A NULL rating row counts unrated rounds.
SELECT r.rating, CAST(COUNT(*) AS INTEGER) AS rounds
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
GROUP BY r.rating ORDER BY r.rating;

-- name: StatsByPlatform :many
-- Platforms are free text grouped as stored. Only movie/TV collect a platform, so the
-- NULL row counts movie/TV rounds without one; other types without one are left out.
SELECT r.platform, CAST(COUNT(*) AS INTEGER) AS rounds
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
    AND (r.platform IS NOT NULL OR w.type IN ('movie', 'tv'))
GROUP BY r.platform ORDER BY rounds DESC, r.platform;

-- name: CountUndatedRounds :one
-- All-time: a round without a valid watched date (YYYY-MM-DD) cannot fall into any period.
SELECT CAST(COUNT(*) AS INTEGER)
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND (r.finished_at IS NULL OR r.finished_at NOT GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]');
