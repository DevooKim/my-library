-- name: ListWorks :many
SELECT sqlc.embed(works), sqlc.embed(entries)
FROM entries JOIN works ON works.id = entries.work_id
WHERE works.removed_at IS NULL
ORDER BY entries.updated_at DESC, entries.work_id;

-- name: GetWork :one
SELECT sqlc.embed(works), sqlc.embed(entries)
FROM entries JOIN works ON works.id = entries.work_id
WHERE works.id = ?;

-- name: UpdateEntry :exec
UPDATE entries SET
    status = COALESCE(sqlc.narg(status), status),
    rating = CASE WHEN CAST(sqlc.arg(set_rating) AS BOOLEAN) THEN sqlc.narg(rating) ELSE rating END,
    review = CASE WHEN CAST(sqlc.arg(set_review) AS BOOLEAN) THEN sqlc.narg(review) ELSE review END,
    platform = CASE WHEN CAST(sqlc.arg(set_platform) AS BOOLEAN) THEN sqlc.narg(platform) ELSE platform END,
    started_at = CASE
        WHEN CAST(sqlc.arg(set_started_at) AS BOOLEAN) THEN sqlc.narg(started_at)
        WHEN sqlc.narg(status) = 'in_progress' AND status <> 'in_progress' AND NOT seen_in_progress AND started_at IS NULL
            THEN sqlc.arg(today)
        ELSE started_at END,
    finished_at = CASE
        WHEN CAST(sqlc.arg(set_finished_at) AS BOOLEAN) THEN sqlc.narg(finished_at)
        WHEN sqlc.narg(status) = 'done' AND status <> 'done' AND NOT seen_done AND finished_at IS NULL
            THEN sqlc.arg(today)
        ELSE finished_at END,
    seen_in_progress = seen_in_progress OR status = 'in_progress' OR COALESCE(sqlc.narg(status) = 'in_progress', 0),
    seen_done = seen_done OR status = 'done' OR COALESCE(sqlc.narg(status) = 'done', 0),
    updated_at = sqlc.arg(updated_at)
WHERE work_id = sqlc.arg(work_id);

-- name: InsertSeedWork :execrows
INSERT INTO works (
    id, type, source, source_id, title, original_title, creators, release_date, runtime_min,
    episode_count, episode_runtime, duration_sec, page_count, description, url, dominant_color, extra,
    created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING;

-- name: InsertSeedEntry :exec
INSERT INTO entries (id, work_id, status, rating, review, started_at, finished_at, seen_in_progress, seen_done, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(work_id), sqlc.arg(status), sqlc.narg(rating), sqlc.narg(review),
    sqlc.narg(started_at), sqlc.narg(finished_at), sqlc.arg(status) = 'in_progress',
    sqlc.arg(status) = 'done', sqlc.arg(created_at), sqlc.arg(updated_at));

-- name: FindWorkBySource :one
SELECT id FROM works WHERE source = ? AND source_id = ?;

-- name: FindBookByISBN :one
-- Kakao and Naver both key books by ISBN, so either source means a duplicate.
SELECT id FROM works
WHERE type = 'book' AND source IN ('kakao', 'naver') AND source_id = ?
ORDER BY removed_at IS NOT NULL, created_at, id LIMIT 1;

-- name: FindWorksBySourceIDs :many
SELECT id, source, source_id FROM works WHERE removed_at IS NULL AND source_id IN (sqlc.slice(source_ids));

-- name: FindWorksWithEntriesBySourceIDs :many
SELECT w.id, w.type, w.source, w.source_id, w.title, w.release_date, w.poster_path, e.status, e.rating
FROM works w JOIN entries e ON e.work_id = w.id
WHERE w.removed_at IS NULL AND w.source = sqlc.arg(source) AND w.source_id IN (sqlc.slice(source_ids));

-- name: FindTVSeriesWorks :many
SELECT w.id, w.type, w.source, w.source_id, w.title, w.release_date, w.poster_path, e.status, e.rating
FROM works w JOIN entries e ON e.work_id = w.id
WHERE w.removed_at IS NULL AND w.type = 'tv' AND w.source = 'tmdb'
    AND (w.source_id = sqlc.arg(series_id) OR substr(w.source_id, 1, length(sqlc.arg(season_prefix))) = sqlc.arg(season_prefix))
ORDER BY w.release_date IS NULL, w.release_date, w.source_id;

-- name: ListTVSources :many
-- Oldest first, so a map keyed by series ends with the season added last.
SELECT id, source_id FROM works
WHERE removed_at IS NULL AND source = 'tmdb' AND type = 'tv' ORDER BY created_at, id;

-- name: InsertWork :execrows
INSERT INTO works (
    id, type, source, source_id, title, original_title, creators, release_date, runtime_min,
    episode_count, episode_runtime, duration_sec, page_count, description, url, extra,
    created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING;

-- name: GetRegistration :one
SELECT works.created_at AS work_created_at, entries.created_at AS entry_created_at,
    entries.updated_at AS entry_updated_at
FROM works JOIN entries ON entries.work_id = works.id
WHERE works.id = ? AND works.removed_at IS NULL;

-- name: RemoveMembership :execrows
UPDATE works SET removed_at = COALESCE(removed_at, sqlc.arg(removed_at)) WHERE id = sqlc.arg(id);

-- name: RestoreMembership :execrows
UPDATE works SET removed_at = NULL WHERE id = ? AND removed_at IS NOT NULL;

-- name: DeleteWorkTags :exec
DELETE FROM work_tags WHERE work_id = ?;

-- name: DeleteEntry :exec
DELETE FROM entries WHERE work_id = ?;

-- name: DeleteWorkJobs :exec
-- Every job whose subject is a work. Provider-level jobs (watch.*) are shared and stay.
DELETE FROM jobs WHERE subject_id = ? AND kind IN ('image.poster', 'image.backdrop', 'tmdb.cast', 'tmdb.watch', 'ai.youtube_summary');

-- name: DeleteWork :execrows
DELETE FROM works WHERE id = ?;

-- name: DeleteWorkRounds :exec
DELETE FROM rounds WHERE work_id = ?;

-- name: EntryExists :one
SELECT EXISTS (
    SELECT 1 FROM entries JOIN works ON works.id = entries.work_id
    WHERE entries.work_id = ? AND works.removed_at IS NULL
);

-- name: ListRounds :many
SELECT * FROM rounds WHERE work_id = ? ORDER BY number;

-- name: FindRoundByRequest :one
SELECT number FROM rounds WHERE work_id = ? AND request_id = ?;

-- name: NextRoundNumber :one
-- Callers hold the write transaction (_txlock=immediate); UNIQUE(work_id, number) is the backstop.
SELECT CAST(COALESCE(MAX(number), 0) + 1 AS INTEGER) AS next, CAST(COUNT(*) FILTER (WHERE number = 1) AS INTEGER) AS has_first
FROM rounds WHERE work_id = ?;

-- name: InsertRound :exec
INSERT INTO rounds (id, work_id, number, finished_at, rating, platform, request_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateRound :execrows
UPDATE rounds SET
    finished_at = CASE WHEN CAST(sqlc.arg(set_finished_at) AS BOOLEAN) THEN sqlc.narg(finished_at) ELSE finished_at END,
    rating = CASE WHEN CAST(sqlc.arg(set_rating) AS BOOLEAN) THEN sqlc.narg(rating) ELSE rating END,
    platform = CASE WHEN CAST(sqlc.arg(set_platform) AS BOOLEAN) THEN sqlc.narg(platform) ELSE platform END,
    updated_at = sqlc.arg(updated_at)
WHERE work_id = sqlc.arg(work_id) AND number = sqlc.arg(number) AND number > 1;

-- name: DeleteRound :execrows
DELETE FROM rounds WHERE work_id = sqlc.arg(work_id) AND number = sqlc.arg(number) AND number > 1;

-- name: ShiftRoundNumber :exec
UPDATE rounds SET number = sqlc.arg(next), updated_at = sqlc.arg(updated_at)
WHERE work_id = sqlc.arg(work_id) AND number = sqlc.arg(number);

-- name: TouchEntry :exec
UPDATE entries SET updated_at = ? WHERE work_id = ?;

-- name: HasLaterRounds :one
-- Undo must not delete rounds added after registration, even within the same millisecond.
SELECT EXISTS (SELECT 1 FROM rounds WHERE work_id = ? AND number > 1);

-- name: SetWorkCast :execrows
-- Only extra.cast changes; json_set keeps the other keys, including image job candidates.
UPDATE works SET extra = json_set(extra, '$.cast', json(sqlc.arg(cast))) WHERE id = sqlc.arg(id);

-- name: ListWatchProviders :many
SELECT * FROM watch_providers ORDER BY id;

-- name: GetWatchProvider :one
SELECT * FROM watch_providers WHERE id = ?;

-- name: UpsertWatchProvider :exec
-- A stored logo is kept even when TMDB later lists a different logo source.
INSERT INTO watch_providers (id, name, logo_source, updated_at) VALUES (?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    name = excluded.name,
    logo_source = CASE WHEN watch_providers.logo_path IS NULL THEN excluded.logo_source ELSE watch_providers.logo_source END,
    updated_at = excluded.updated_at;

-- name: SetWatchProviderLogo :execrows
UPDATE watch_providers SET logo_path = ?, updated_at = ?
WHERE id = ? AND logo_source = ? AND logo_path IS NULL;

-- name: SetWorkCastIfEmpty :execrows
-- Backfill only: never replaces a stored cast. 0 rows means filled meanwhile or deleted.
UPDATE works SET extra = json_set(extra, '$.cast', json(sqlc.arg(cast)))
WHERE id = sqlc.arg(id) AND COALESCE(json_array_length(extra, '$.cast'), 0) = 0;

-- name: SetWorkWatch :execrows
-- Only extra.watch changes; 0 rows means the work was deleted meanwhile.
UPDATE works SET extra = json_set(extra, '$.watch', json(sqlc.arg(watch))) WHERE id = sqlc.arg(id);

-- name: SelectRegistrationPlatform :exec
-- Keep updated_at unchanged: automatic metadata must not disable registration undo.
UPDATE entries SET platform = sqlc.arg(platform)
WHERE work_id = sqlc.arg(work_id) AND platform IS NULL AND updated_at = created_at
    AND EXISTS (SELECT 1 FROM jobs WHERE kind = sqlc.arg(job_kind) AND subject_id = entries.work_id AND priority = sqlc.arg(job_priority))
    AND EXISTS (SELECT 1 FROM works WHERE id = entries.work_id AND json_type(extra, '$.watch') IS NULL);

-- name: GetWorkSource :one
SELECT type, source, source_id, CAST(COALESCE(json_array_length(extra, '$.cast'), 0) AS INTEGER) AS cast_count
FROM works WHERE id = ?;

-- name: ListTMDBBackfill :many
SELECT id, CAST(COALESCE(json_array_length(extra, '$.cast'), 0) AS INTEGER) AS cast_count,
    CAST(json_type(extra, '$.watch') IS NOT NULL AS INTEGER) AS has_watch
FROM works WHERE source = 'tmdb' AND type IN ('movie', 'tv') ORDER BY created_at DESC, id;
