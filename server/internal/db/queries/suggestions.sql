-- name: GetAISuggestions :one
SELECT local_date, suggestions_json FROM ai_suggestions WHERE id = 1;

-- name: PutAISuggestions :exec
INSERT INTO ai_suggestions (id, local_date, created_at, suggestions_json) VALUES (1, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET local_date = excluded.local_date, created_at = excluded.created_at,
    suggestions_json = excluded.suggestions_json;

-- name: RecentSuggestionPrompts :many
SELECT prompt FROM ai_messages ORDER BY id DESC LIMIT 10;

-- Titles the person rated 4.0 stars or higher (rating >= 8), newest rating first.
-- Only title and type: reviews and descriptions never reach the example prompt.
-- name: LikedSuggestionWorks :many
SELECT works.title, works.type
FROM entries JOIN works ON works.id = entries.work_id
WHERE works.removed_at IS NULL AND entries.rating IS NOT NULL AND entries.rating >= 8
ORDER BY entries.updated_at DESC, works.id
LIMIT 10;
