-- name: GetSummaryWork :one
SELECT id, type, source, source_id, title, creators, COALESCE(description, '') AS description
FROM works WHERE id = ?;

-- name: LatestAIJob :one
SELECT id, status, attempts, error, created_at, updated_at FROM jobs
WHERE kind = sqlc.arg(kind) AND subject_id = sqlc.arg(subject_id)
ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- name: ActiveAIJob :one
SELECT id, status, attempts, error, created_at, updated_at FROM jobs
WHERE kind = sqlc.arg(kind) AND subject_id = sqlc.arg(subject_id) AND status IN ('queued', 'running')
ORDER BY created_at DESC, rowid DESC LIMIT 1;

-- name: GetTranscript :one
SELECT source, lang, content, updated_at FROM transcripts WHERE work_id = ?;

-- name: UpsertTranscript :exec
INSERT INTO transcripts (id, work_id, source, lang, content, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(work_id), sqlc.arg(source), sqlc.narg(lang), sqlc.arg(content), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (work_id) DO UPDATE SET source = excluded.source, lang = excluded.lang,
    content = excluded.content, updated_at = excluded.updated_at;

-- name: GetAISummary :one
SELECT summary, source, model, prompt_version, input_hash, created_at, updated_at FROM ai_summaries WHERE work_id = ?;

-- name: UpsertAISummary :exec
INSERT INTO ai_summaries (id, work_id, summary, source, model, prompt_version, input_hash, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(work_id), sqlc.arg(summary), sqlc.arg(source), sqlc.arg(model), sqlc.arg(prompt_version),
    sqlc.arg(input_hash), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (work_id) DO UPDATE SET summary = excluded.summary, source = excluded.source, model = excluded.model,
    prompt_version = excluded.prompt_version, input_hash = excluded.input_hash, updated_at = excluded.updated_at;

-- Regenerate: the stored summary stays visible but is no longer reused.
-- name: ForgetAISummaryInput :exec
UPDATE ai_summaries SET input_hash = NULL WHERE work_id = ?;

-- name: WorkTagsBySource :many
SELECT tags.name, work_tags.source FROM work_tags JOIN tags ON tags.id = work_tags.tag_id
WHERE work_tags.work_id = ? ORDER BY work_tags.created_at, work_tags.rowid;

-- Existing tag names, most used first, offered to the model for reuse.
-- name: PopularTagNames :many
SELECT tags.name FROM tags JOIN work_tags ON work_tags.tag_id = tags.id
GROUP BY tags.id ORDER BY COUNT(*) DESC, tags.name LIMIT sqlc.arg(limit);

-- name: DeleteAIWorkTags :exec
DELETE FROM work_tags WHERE work_id = ? AND source = 'ai';

-- name: InsertTag :exec
INSERT INTO tags (id, name) VALUES (?, ?) ON CONFLICT (name) DO NOTHING;

-- name: TagIDByName :one
SELECT id FROM tags WHERE name = ?;

-- A tag the user already put on the work stays theirs.
-- name: InsertAIWorkTag :exec
INSERT INTO work_tags (work_id, tag_id, source, created_at) VALUES (sqlc.arg(work_id), sqlc.arg(tag_id), 'ai', sqlc.arg(now))
ON CONFLICT (work_id, tag_id) DO NOTHING;
