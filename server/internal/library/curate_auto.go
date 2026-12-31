package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"my-library/server/internal/db"
	"my-library/server/internal/llm"
)

var autoPrompt = llm.MustPrompt("curate_auto", 2)

// Null workId represents a new suggestion. With an empty wishlist it is
// the only allowed value; an empty enum would not be a valid schema.
func autoSchema(ids []string) (llm.Schema, error) {
	choices := []any{nil}
	for _, id := range ids {
		choices = append(choices, id)
	}
	enum, err := json.Marshal(choices)
	if err != nil {
		return llm.Schema{}, fmt.Errorf("encode auto candidate ids: %w", err)
	}
	return llm.NewSchema("curate_auto", fmt.Appendf(nil, `{
		"type": "object",
		"properties": {
			"message": {"type": "string", "maxLength": 200},
			"items": {"type": "array", "maxItems": %d, "items": {
				"type": "object",
				"properties": {
					"workId": {"type": ["string", "null"], "enum": %s},
					"title": {"type": ["string", "null"], "minLength": 1, "maxLength": 200},
					"originalTitle": {"type": ["string", "null"], "maxLength": 200},
					"type": {"type": ["string", "null"], "enum": ["movie", "tv", null]},
					"year": {"type": ["integer", "null"], "minimum": 1870, "maximum": 2100},
					"reason": {"type": "string", "minLength": 1, "maxLength": 300}
				},
				"required": ["workId", "title", "originalTitle", "type", "year", "reason"],
				"additionalProperties": false
			}}
		},
		"required": ["message", "items"],
		"additionalProperties": false
	}`, autoMax, enum))
}

type autoItem struct {
	WorkID *string `json:"workId"`
	suggestion
}

type autoOut struct {
	Message string     `json:"message"`
	Items   []autoItem `json:"items"`
}

func (c *Curator) auto(ctx context.Context, q *db.Queries, out CurateResult, input map[string]any, ids []string, allowed map[string]bool) (CurateResult, error) {
	avoid, err := c.autoAvoidTitles(ctx, ids)
	if err != nil {
		return out, err
	}
	input["avoid"] = avoid
	raw, err := json.Marshal(input)
	if err != nil {
		return out, fmt.Errorf("encode auto input: %w", err)
	}
	schema, err := autoSchema(ids)
	if err != nil {
		return out, err
	}
	pctx, cancel := context.WithTimeout(ctx, CurateDiscoverBudget)
	got, _, err := llm.Decode(pctx, c.LLM, llm.Request{
		Prompt: autoPrompt, Profile: llm.Fast, Schema: schema, Input: string(raw), Timeout: CurateDiscoverBudget,
	}, func(v autoOut) error { return checkAutoItems(v.Items, allowed) })
	cancel()
	if err != nil {
		return c.fail(out, err)
	}

	var items []suggestion
	for _, item := range got.Items {
		if item.WorkID == nil {
			items = append(items, item.suggestion)
		}
	}
	finds, failed, err := c.verifySuggestions(ctx, q, items, true)
	if err != nil {
		return out, err
	}
	out.CatalogFailed = failed
	if !failed {
		if err := c.excludeManualWorks(ctx, finds); err != nil {
			return out, err
		}
	}
	nextFind := 0
	for _, item := range got.Items {
		rank := len(out.Picks) + len(out.Finds) + 1
		if rank > autoPicks {
			break
		}
		if item.WorkID == nil {
			find := finds[nextFind]
			nextFind++
			if find != nil && !failed && len(out.Finds) < autoFinds {
				find.Rank = rank
				out.Finds = append(out.Finds, *find)
			}
			continue
		}
		pick, err := loadWishlistPick(ctx, q, *item.WorkID, item.Reason)
		if err != nil {
			return out, err
		}
		if pick != nil {
			pick.Rank = rank
			out.Picks = append(out.Picks, *pick)
		}
	}
	out.Dropped = len(items) - len(out.Finds)
	if len(out.Picks)+len(out.Finds) > 0 && !failed {
		out.Message = strings.TrimSpace(got.Message)
	}
	return out, nil
}

func (c *Curator) autoAvoidTitles(ctx context.Context, ids []string) ([]string, error) {
	candidateIDs, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("encode avoid-list candidate ids: %w", err)
	}
	rows, err := c.DB.QueryContext(ctx, `SELECT w.title FROM entries e JOIN works w ON w.id = e.work_id
		WHERE w.removed_at IS NULL AND w.id NOT IN (SELECT value FROM json_each(?))
		ORDER BY e.updated_at DESC, w.id LIMIT ?`, string(candidateIDs), avoidTitles)
	if err != nil {
		return nil, fmt.Errorf("load auto avoid titles: %w", err)
	}
	defer rows.Close()
	avoid := []string{}
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			return nil, fmt.Errorf("read auto avoid title: %w", err)
		}
		avoid = append(avoid, title)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read auto avoid titles: %w", err)
	}
	return avoid, nil
}

// The schema steers the model; also reject repeated IDs and mixed fields so a
// bad selection triggers the same single retry as in the wishlist mode.
func checkAutoItems(items []autoItem, allowed map[string]bool) error {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if strings.TrimSpace(item.Reason) == "" {
			return errors.New("empty reason")
		}
		if item.WorkID == nil {
			if strings.TrimSpace(item.Title) == "" || item.Type == "" {
				return errors.New("missing new work metadata")
			}
			continue
		}
		id := *item.WorkID
		if !allowed[id] || seen[id] {
			return errors.New("invalid wishlist pick")
		}
		if item.Title != "" || item.Type != "" || item.OriginalTitle != nil || item.Year != nil {
			return errors.New("wishlist pick has new work metadata")
		}
		seen[id] = true
	}
	return nil
}

// A manually registered work has no TMDB ID. Treat an exact title or
// original-title match of the same type as existing, unless known years differ.
func (c *Curator) excludeManualWorks(ctx context.Context, finds []*DiscoverPick) error {
	hasFind := false
	for _, find := range finds {
		hasFind = hasFind || find != nil
	}
	if !hasFind {
		return nil
	}
	rows, err := c.DB.QueryContext(ctx, `SELECT w.type, w.title, w.original_title, w.release_date
		FROM works w JOIN entries e ON e.work_id = w.id
		WHERE w.source = 'manual' AND w.removed_at IS NULL AND w.type IN ('movie', 'tv')`)
	if err != nil {
		return fmt.Errorf("load manually registered screen works: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, title string
		var orig, date *string
		if err := rows.Scan(&kind, &title, &orig, &date); err != nil {
			return fmt.Errorf("read manually registered screen work: %w", err)
		}
		for i, find := range finds {
			if find == nil || find.Item.Type != kind {
				continue
			}
			it := find.Item
			if y, other := yearOf(date), yearOf(it.ReleaseDate); y != nil && other != nil && *y != *other {
				continue
			}
			if exactTitle(title, orig, it.Title, it.OriginalTitle) {
				finds[i] = nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read manually registered screen works: %w", err)
	}
	return nil
}

func exactTitle(title string, orig *string, other string, otherOrig *string) bool {
	match := func(m matcher) bool {
		return m.score(other) == 3 || otherOrig != nil && m.score(*otherOrig) == 3
	}
	return match(newMatcher(title)) || orig != nil && match(newMatcher(*orig))
}
