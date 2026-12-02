-- AI-3 curator. Read-only queries: the curator never writes works or entries.

-- Taste context: only records rated 3.0 stars or higher (rating >= 6). Unrated and
-- lower-rated records never reach the taste summary.
-- name: CurateTasteRecords :many
SELECT works.id, works.type, works.title, works.release_date, works.creators, works.extra,
    CAST(entries.rating AS INTEGER) AS rating, entries.review,
    CAST(COALESCE((SELECT json_group_array(json_object('name', tags.name, 'source', work_tags.source))
        FROM work_tags JOIN tags ON tags.id = work_tags.tag_id WHERE work_tags.work_id = works.id), '[]') AS TEXT) AS tags
FROM entries JOIN works ON works.id = entries.work_id
WHERE works.removed_at IS NULL AND entries.rating IS NOT NULL AND entries.rating >= 6
ORDER BY entries.rating DESC, entries.updated_at DESC, works.id
LIMIT sqlc.arg(limit);

-- name: CountWishlist :one
SELECT COUNT(*) FROM entries JOIN works ON works.id = entries.work_id WHERE works.removed_at IS NULL AND entries.status = 'wishlist';

-- Wishlist candidates. Only wishlist entries (never watched, in progress or
-- dropped works). minutes is the time one sitting takes: a movie runtime, a
-- TV episode runtime, a video length rounded up; books have none. types is
-- a JSON array of work types or NULL for all; minutes 0 means unknown; with max_minutes set, works
-- without a known time are left out.
-- name: CurateWishlist :many
SELECT w.id, w.type, w.title, w.release_date, w.creators, w.description, w.extra,
    CAST(COALESCE(w.minutes, 0) AS INTEGER) AS minutes,
    CAST(CASE WHEN CAST(sqlc.arg(prefer_short) AS BOOLEAN) THEN COALESCE(w.minutes, 1000000) ELSE 0 END AS INTEGER) AS sort_key
FROM (
    SELECT works.id, works.type, works.title, works.release_date, works.creators, works.description, works.extra,
        CAST(CASE works.type
            WHEN 'movie' THEN works.runtime_min
            WHEN 'tv' THEN works.episode_runtime
            WHEN 'youtube' THEN (works.duration_sec + 59) / 60
        END AS INTEGER) AS minutes,
        entries.created_at AS added_at
    FROM entries JOIN works ON works.id = entries.work_id
    WHERE works.removed_at IS NULL AND entries.status = 'wishlist'
) AS w
WHERE (CAST(sqlc.narg(types) AS TEXT) IS NULL OR instr(CAST(sqlc.narg(types) AS TEXT), '"' || w.type || '"') > 0)
    AND (CAST(sqlc.narg(max_minutes) AS INTEGER) IS NULL OR (w.minutes IS NOT NULL AND w.minutes <= CAST(sqlc.narg(max_minutes) AS INTEGER)))
ORDER BY sort_key, w.added_at DESC, w.id
LIMIT sqlc.arg(limit);

-- Titles already in the library, newest first: a "do not suggest" hint for
-- discovery. Titles only, never ratings or reviews.
-- name: CurateLibraryTitles :many
SELECT works.title FROM entries JOIN works ON works.id = entries.work_id
WHERE works.removed_at IS NULL
ORDER BY entries.updated_at DESC, works.id
LIMIT sqlc.arg(limit);
