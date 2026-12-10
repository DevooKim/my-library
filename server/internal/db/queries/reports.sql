-- AI-4 reports. The extras below sit beside StatsReader.Period in one read
-- snapshot; like the stats queries they read rounds finished in the period
-- (from_date <= finished_at < to_date). Ratings are half stars 1..10.

-- name: ReportRatingSummary :one
-- Rated rounds, their average in stars (one decimal, 0 when none) and rounds
-- rated 9 or 10 (4.5 stars or higher).
SELECT CAST(COUNT(r.rating) AS INTEGER) AS rated,
    CAST(COALESCE(ROUND(AVG(r.rating) / 2.0, 1), 0) AS REAL) AS avg_stars,
    CAST(COUNT(*) FILTER (WHERE r.rating >= 9) AS INTEGER) AS high_rated
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date);

-- name: ReportTopTags :many
-- Tags on the works finished in the period, by distinct works.
SELECT t.name, CAST(COUNT(DISTINCT r.work_id) AS INTEGER) AS works
FROM rounds r
JOIN works w ON w.id = r.work_id
JOIN work_tags wt ON wt.work_id = r.work_id
JOIN tags t ON t.id = wt.tag_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
GROUP BY t.name
ORDER BY works DESC, t.name
LIMIT sqlc.arg(limit);

-- name: ReportTopWorks :many
-- One row per work finished in the period with its best rating there (0 when
-- unrated). Highest first, unrated last, then the latest finish.
SELECT w.id, w.type, w.title, w.release_date, w.poster_path, w.backdrop_path, w.dominant_color, w.thumbhash, w.extra,
    CAST(COALESCE(MAX(r.rating), 0) AS INTEGER) AS best_rating,
    CAST(MAX(r.finished_at) AS TEXT) AS last_finished
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
GROUP BY w.id
ORDER BY best_rating = 0, best_rating DESC, last_finished DESC, w.id
LIMIT sqlc.arg(limit);

-- name: ReportLowWorks :many
-- Rated works finished in the period by their lowest rating there.
SELECT w.id, w.type, w.title, w.release_date, w.poster_path, w.backdrop_path, w.dominant_color, w.thumbhash, w.extra,
    CAST(MIN(r.rating) AS INTEGER) AS low_rating,
    CAST(MAX(r.finished_at) AS TEXT) AS last_finished
FROM rounds r JOIN works w ON w.id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date) AND r.rating IS NOT NULL
GROUP BY w.id
ORDER BY low_rating ASC, last_finished DESC, w.id
LIMIT sqlc.arg(limit);

-- name: ReportReviews :many
-- One-line reviews (entries.review) of works finished in the period, clipped
-- to 200 characters. Best rated first, unrated last.
SELECT w.id, w.type, w.title,
    CAST(COALESCE(MAX(r.rating), 0) AS INTEGER) AS best_rating,
    CAST(substr(trim(e.review), 1, 200) AS TEXT) AS review,
    CAST(MAX(r.finished_at) AS TEXT) AS last_finished
FROM rounds r
JOIN works w ON w.id = r.work_id
JOIN entries e ON e.work_id = r.work_id
WHERE w.removed_at IS NULL
    AND r.finished_at IS NOT NULL
    AND r.finished_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
    AND r.finished_at >= sqlc.arg(from_date) AND r.finished_at < sqlc.arg(to_date)
    AND e.review IS NOT NULL AND length(trim(e.review)) > 0
GROUP BY w.id
ORDER BY best_rating = 0, best_rating DESC, last_finished DESC, w.id
LIMIT sqlc.arg(limit);

-- name: UpsertReport :exec
-- A new period adds a row; regenerating replaces stats and narrative together
-- and keeps created_at.
INSERT INTO reports (id, unit, period_label, stats_json, narrative_json, model, prompt_version, input_hash, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(unit), sqlc.arg(period_label), sqlc.arg(stats_json), sqlc.arg(narrative_json),
    sqlc.arg(model), sqlc.arg(prompt_version), sqlc.arg(input_hash), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (period_label) DO UPDATE SET
    stats_json = excluded.stats_json,
    narrative_json = excluded.narrative_json,
    model = excluded.model,
    prompt_version = excluded.prompt_version,
    input_hash = excluded.input_hash,
    updated_at = excluded.updated_at;

-- name: GetReport :one
SELECT * FROM reports WHERE period_label = sqlc.arg(period_label);

-- name: ListReports :many
-- Newest period first (a year sorts after its months).
SELECT * FROM reports ORDER BY period_label DESC LIMIT sqlc.arg(limit);

-- name: CountReport :one
SELECT COUNT(*) FROM reports WHERE period_label = sqlc.arg(period_label);
