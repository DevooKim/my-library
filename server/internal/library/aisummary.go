package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"my-library/server/internal/db"
	"my-library/server/internal/jobs"
	"my-library/server/internal/llm"
	"my-library/server/internal/media/youtube"
)

// ErrNotYouTube is returned when an AI summary is asked for a work that is not a YouTube video.
var ErrNotYouTube = errors.New("not a youtube work")

// Bounds of one summary. A long transcript is split into at most
// SummaryMaxChunks parts of SummaryChunkRunes (map), whose notes are then
// summarized together (reduce). Text beyond that is not sent.
const (
	SummaryChunkRunes   = 8_000
	SummaryMaxChunks    = 5
	SummaryLineRunes    = 120
	TagMaxRunes         = 24
	summaryMinTags      = 3
	summaryMaxTags      = 5
	reuseTagLimit       = 100
	minDescriptionRunes = 20
	// One LLM attempt; the client retries malformed output once, so a call
	// can take twice this.
	summaryCallTimeout = 60 * time.Second
	// AISummaryJobTimeout covers yt-dlp plus every call of the largest
	// map-reduce (chunks + final, each possibly retried once). A deadline
	// counts as a failed attempt, so it must never cut a normal run short.
	AISummaryJobTimeout = youtube.DefaultYtDlpTimeout + (SummaryMaxChunks+1)*2*summaryCallTimeout + time.Minute
	// AISummaryAttempts bounds retries of transient LLM errors (rate limit,
	// timeout, provider, network).
	AISummaryAttempts = 3
)

// Reason codes stored in jobs.error and returned by the API.
const (
	ReasonNoSource     = "no_source"      // no subtitles and no (usable) description
	ReasonNotYouTube   = "not_youtube"    // the work is not a YouTube video
	ReasonWorkNotFound = "work_not_found" // deleted before the job ran
	ReasonInterrupted  = "interrupted"    // the server stopped mid-run too many times
	ReasonInternal     = "internal"       // anything else (details are in the server log)
)

// AISummaryReasons lists every reason code (OpenAPI enum).
var AISummaryReasons = []string{
	ReasonNoSource, ReasonNotYouTube, ReasonWorkNotFound, ReasonInterrupted, ReasonInternal,
	string(llm.KindDisabled), string(llm.KindNotConfigured), string(llm.KindInvalidOutput), string(llm.KindTruncated),
	string(llm.KindRefused), string(llm.KindCanceled), string(llm.KindTimeout), string(llm.KindRateLimited),
	string(llm.KindQuota), string(llm.KindAuth), string(llm.KindBadRequest), string(llm.KindProvider), string(llm.KindNetwork),
}

var (
	summaryPrompt = llm.MustPrompt("youtube_summary", 1)
	chunkPrompt   = llm.MustPrompt("youtube_chunk", 1)
	summarySchema = llm.MustSchema("youtube_summary", `{
		"type": "object",
		"properties": {
			"summary": {"type": "array", "minItems": 3, "maxItems": 3,
				"items": {"type": "string", "minLength": 1, "maxLength": `+strconv.Itoa(SummaryLineRunes)+`}},
			"tags": {"type": "array", "minItems": 3, "maxItems": 5,
				"items": {"type": "string", "minLength": 1, "maxLength": 40}}
		},
		"required": ["summary", "tags"],
		"additionalProperties": false
	}`)
	chunkSchema = llm.MustSchema("youtube_chunk", `{
		"type": "object",
		"properties": {
			"notes": {"type": "array", "minItems": 1, "maxItems": 6,
				"items": {"type": "string", "minLength": 1, "maxLength": 200}}
		},
		"required": ["notes"],
		"additionalProperties": false
	}`)
)

// AISummaries makes YouTube summaries and AI tags. Jobs are only added by
// Request (the detail page's button); nothing here runs on registration,
// backfill or startup.
type AISummaries struct {
	DB          *sql.DB
	LLM         *llm.Client // nil reads as disabled
	Transcripts youtube.TranscriptFetcher
	// Notify, when set, is told that a job started running (terminal states
	// come from the queue's own events). It must not block.
	Notify func(workID, status string)
	Now    func() time.Time
}

func (s *AISummaries) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *AISummaries) stamp() string { return s.now().UTC().Format(db.TimestampLayout) }

// Register adds the summary kind to q. It is registered even when AI is off,
// so a job left from an earlier run ends with a reason instead of waiting forever.
func (s *AISummaries) Register(q *jobs.Queue) {
	q.Register(jobs.KindAIYouTubeSummary, s.Run, jobs.HandlerOptions{Timeout: AISummaryJobTimeout, MaxAttempts: AISummaryAttempts})
}

// AISummaryState is what the detail page shows.
type AISummaryState struct {
	Availability string   `json:"availability" enum:"ready,disabled,not_configured" doc:"ready: a summary can be requested. disabled/not_configured: requests add no job; see /api/ai/status."`
	Status       string   `json:"status" enum:"none,queued,running,done,failed,skipped" doc:"State of the latest request. none: never requested."`
	Reason       string   `json:"reason,omitempty" required:"false" enum:"no_source,not_youtube,work_not_found,interrupted,internal,disabled,not_configured,invalid_output,truncated,refused,canceled,timeout,rate_limited,quota,auth,bad_request,provider,network" doc:"Why the latest job failed or was skipped, or why a queued job is waiting to retry. A code, never provider text."`
	JobID        string   `json:"jobId,omitempty" required:"false"`
	Summary      []string `json:"summary" nullable:"false" doc:"Three Korean lines, or empty when there is no summary yet. Kept when a later request fails."`
	AITags       []string `json:"aiTags" nullable:"false" doc:"Tags from the latest summary (work_tags.source=ai)."`
	UserTags     []string `json:"userTags" nullable:"false" doc:"Tags the user added (work_tags.source=user). AI never changes these."`
	Model        string   `json:"model,omitempty" required:"false"`
	Source       string   `json:"source,omitempty" required:"false" enum:"ytdlp,description" doc:"What the summary was made from: subtitles or the video description."`
	GeneratedAt  string   `json:"generatedAt,omitempty" required:"false"`
}

func availability(c *llm.Client) string {
	st := c.Status()
	switch {
	case !st.Enabled:
		return string(llm.KindDisabled)
	case !st.Configured:
		return string(llm.KindNotConfigured)
	default:
		return "ready"
	}
}

func (s *AISummaries) youtubeWork(ctx context.Context, q *db.Queries, id string) (db.GetSummaryWorkRow, error) {
	w, err := q.GetSummaryWork(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return w, ErrWorkNotFound
	}
	if err != nil {
		return w, fmt.Errorf("load work: %w", err)
	}
	if w.Type != "youtube" {
		return w, ErrNotYouTube
	}
	return w, nil
}

// State reports the latest request and the stored summary of a YouTube work.
func (s *AISummaries) State(ctx context.Context, workID string) (AISummaryState, error) {
	q := db.New(s.DB)
	if _, err := s.youtubeWork(ctx, q, workID); err != nil {
		return AISummaryState{}, err
	}
	out := AISummaryState{Availability: availability(s.LLM), Status: "none", Summary: []string{}, AITags: []string{}, UserTags: []string{}}
	job, err := q.LatestAIJob(ctx, db.LatestAIJobParams{Kind: jobs.KindAIYouTubeSummary, SubjectID: workID})
	switch {
	case err == nil:
		out.Status, out.JobID = job.Status, job.ID
		if job.Error != nil && job.Status != jobs.StatusDone {
			out.Reason = ReasonCode(*job.Error)
		}
	case !errors.Is(err, sql.ErrNoRows):
		return out, fmt.Errorf("load summary job: %w", err)
	}
	sum, err := q.GetAISummary(ctx, workID)
	switch {
	case err == nil:
		if json.Unmarshal([]byte(sum.Summary), &out.Summary) != nil {
			return out, errors.New("decode stored summary")
		}
		out.Model, out.Source, out.GeneratedAt = sum.Model, sum.Source, sum.UpdatedAt
	case !errors.Is(err, sql.ErrNoRows):
		return out, fmt.Errorf("load summary: %w", err)
	}
	tags, err := q.WorkTagsBySource(ctx, workID)
	if err != nil {
		return out, fmt.Errorf("load tags: %w", err)
	}
	for _, t := range tags {
		if t.Source == "ai" {
			out.AITags = append(out.AITags, t.Name)
		} else {
			out.UserTags = append(out.UserTags, t.Name)
		}
	}
	return out, nil
}

// Request queues a summary job for a YouTube work unless one is already
// queued or running (then that job is returned). regenerate makes the job
// write a new summary even when the input is unchanged. When AI is disabled
// or not configured nothing is queued and the state says why. added reports
// whether a new job was queued.
func (s *AISummaries) Request(ctx context.Context, workID string, regenerate bool) (state AISummaryState, added bool, err error) {
	if avail := availability(s.LLM); avail != "ready" {
		state, err = s.State(ctx, workID)
		return state, false, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return state, false, fmt.Errorf("begin summary request: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	if _, err := s.youtubeWork(ctx, q, workID); err != nil {
		return state, false, err
	}
	active, err := q.ActiveAIJob(ctx, db.ActiveAIJobParams{Kind: jobs.KindAIYouTubeSummary, SubjectID: workID})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return state, false, fmt.Errorf("load summary job: %w", err)
	}
	running := err == nil && active.Status == jobs.StatusRunning
	// A running job already read its input; a queued one has not.
	if regenerate && !running {
		if err := q.ForgetAISummaryInput(ctx, workID); err != nil {
			return state, false, fmt.Errorf("forget summary input: %w", err)
		}
	}
	id, err := randomID()
	if err != nil {
		return state, false, err
	}
	// One statement, so two presses never make two jobs.
	r, err := tx.ExecContext(ctx, `
INSERT INTO jobs (id, kind, subject_id, priority, run_after, created_at, updated_at)
SELECT ?1, ?2, ?3, ?4, ?5, ?5, ?5
WHERE NOT EXISTS (SELECT 1 FROM jobs WHERE kind = ?2 AND subject_id = ?3 AND status IN ('queued', 'running'))`,
		id, jobs.KindAIYouTubeSummary, workID, jobs.PriorityNew, s.stamp())
	if err != nil {
		return state, false, fmt.Errorf("queue summary job: %w", err)
	}
	n, _ := r.RowsAffected()
	if err := tx.Commit(); err != nil {
		return state, false, fmt.Errorf("commit summary request: %w", err)
	}
	state, err = s.State(ctx, workID)
	return state, n == 1, err
}

// reason is a job outcome whose message is exactly a reason code.
type reason string

func (r reason) Error() string { return string(r) }

// ReasonCode maps the text stored in jobs.error to a reason code. Anything
// that is not one of ours (e.g. the queue's own messages) is generalized.
func ReasonCode(stored string) string {
	if slices.Contains(AISummaryReasons, stored) {
		return stored
	}
	switch {
	case strings.Contains(stored, "interrupted"):
		return ReasonInterrupted
	case strings.Contains(stored, "deadline"):
		return string(llm.KindTimeout)
	default:
		return ReasonInternal
	}
}

// llmOutcome turns an LLM error into a job outcome: transient kinds retry
// with backoff, everything else fails at once with its kind as the reason.
func llmOutcome(ctx context.Context, err error) error {
	kind := llm.KindOf(err)
	switch kind {
	case llm.KindRateLimited, llm.KindTimeout, llm.KindProvider, llm.KindNetwork:
		return jobs.Retry(reason(kind))
	case llm.KindCanceled:
		if ctx.Err() != nil {
			return ctx.Err() // shutdown or the job deadline: the queue decides
		}
		return jobs.Retry(reason(kind))
	default:
		return reason(kind)
	}
}

// Run is the job handler for one work.
func (s *AISummaries) Run(ctx context.Context, workID string) error {
	if s.Notify != nil {
		s.Notify(workID, jobs.StatusRunning)
	}
	q := db.New(s.DB)
	work, err := s.youtubeWork(ctx, q, workID)
	switch {
	case errors.Is(err, ErrWorkNotFound):
		return jobs.Skip(ReasonWorkNotFound)
	case errors.Is(err, ErrNotYouTube):
		return jobs.Skip(ReasonNotYouTube)
	case err != nil:
		return jobs.Retry(err)
	}
	if avail := availability(s.LLM); avail != "ready" {
		return reason(avail)
	}
	src, err := s.source(ctx, q, work)
	if err != nil {
		return err
	}
	model := s.LLM.Status().ModelBatch
	hash := inputHash(model, src)
	if prev, err := q.GetAISummary(ctx, workID); err == nil && prev.InputHash != nil && *prev.InputHash == hash {
		return nil // same input: reuse the stored summary and tags
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return jobs.Retry(fmt.Errorf("load summary: %w", err))
	}
	existing, err := q.PopularTagNames(ctx, reuseTagLimit)
	if err != nil {
		return jobs.Retry(fmt.Errorf("load tag names: %w", err))
	}
	out, err := s.summarize(ctx, work, src, existing)
	if err != nil {
		return err
	}
	return s.store(ctx, workID, src.kind, model, hash, out)
}

type sourceText struct {
	kind string // ytdlp | description
	lang string
	text string
}

// source returns stored subtitles, or fetches them, or falls back to the
// description. Subtitles are kept so a new summary does not download again;
// a description is read fresh every time.
func (s *AISummaries) source(ctx context.Context, q *db.Queries, work db.GetSummaryWorkRow) (sourceText, error) {
	if t, err := q.GetTranscript(ctx, work.ID); err == nil && t.Source == "ytdlp" {
		lang := ""
		if t.Lang != nil {
			lang = *t.Lang
		}
		return sourceText{kind: "ytdlp", lang: lang, text: t.Content}, nil
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return sourceText{}, jobs.Retry(fmt.Errorf("load transcript: %w", err))
	}
	var src sourceText
	if s.Transcripts != nil && work.Source == "youtube" && youtube.ValidID(work.SourceID) {
		t, err := s.Transcripts.Fetch(ctx, work.SourceID)
		switch {
		case err == nil && strings.TrimSpace(t.Text) != "":
			src = sourceText{kind: "ytdlp", lang: t.Lang, text: t.Text}
		case ctx.Err() != nil:
			return src, ctx.Err()
		case err != nil && !errors.Is(err, youtube.ErrNoTranscript) && !errors.Is(err, youtube.ErrToolMissing):
			// Logged without the error text: it may hold the video's metadata.
			log.Printf("ai summary: subtitles unavailable for %s; using the description", work.ID)
		}
	}
	if src.kind == "" {
		desc := strings.TrimSpace(work.Description)
		if utf8.RuneCountInString(desc) < minDescriptionRunes {
			return src, jobs.Skip(ReasonNoSource)
		}
		src = sourceText{kind: "description", text: desc}
	}
	var lang *string
	if src.lang != "" {
		lang = &src.lang
	}
	id, err := randomID()
	if err != nil {
		return src, err
	}
	if err := q.UpsertTranscript(ctx, db.UpsertTranscriptParams{
		ID: id, WorkID: work.ID, Source: src.kind, Lang: lang, Content: src.text, Now: s.stamp(),
	}); err != nil {
		if isForeignKey(err) {
			return src, jobs.Skip(ReasonWorkNotFound)
		}
		return src, jobs.Retry(fmt.Errorf("store transcript: %w", err))
	}
	return src, nil
}

func isForeignKey(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY")
}

func inputHash(model string, src sourceText) string {
	h := sha256.New()
	for _, part := range []string{
		summaryPrompt.Name, strconv.Itoa(summaryPrompt.Version), chunkPrompt.Name, strconv.Itoa(chunkPrompt.Version),
		strconv.Itoa(SummaryChunkRunes), strconv.Itoa(SummaryMaxChunks), model, src.kind, src.text,
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

type summaryOutput struct {
	Summary []string `json:"summary"`
	Tags    []string `json:"tags"`
}

type chunkOutput struct {
	Notes []string `json:"notes"`
}

func (s *AISummaries) summarize(ctx context.Context, work db.GetSummaryWorkRow, src sourceText, existing []string) (summaryOutput, error) {
	var channel string
	var creators []string
	if json.Unmarshal([]byte(work.Creators), &creators) == nil && len(creators) > 0 {
		channel = creators[0]
	}
	final := map[string]any{"title": work.Title, "channel": channel, "existingTags": nonNil(existing)}
	chunks := SplitText(src.text, SummaryChunkRunes, SummaryMaxChunks)
	switch {
	case len(chunks) <= 1 && src.kind == "description":
		final["sourceKind"], final["text"] = "description", src.text
	case len(chunks) <= 1:
		final["sourceKind"], final["text"] = "subtitles", src.text
	default:
		notes := make([][]string, 0, len(chunks))
		for i, part := range chunks {
			input, err := json.Marshal(map[string]any{"title": work.Title, "channel": channel, "part": i + 1, "parts": len(chunks), "text": part})
			if err != nil {
				return summaryOutput{}, fmt.Errorf("encode chunk input: %w", err)
			}
			out, _, err := llm.Decode(ctx, s.LLM, llm.Request{
				Prompt: chunkPrompt, Profile: llm.Batch, Schema: chunkSchema, Input: string(input), Timeout: summaryCallTimeout,
			}, func(v chunkOutput) error {
				for _, n := range v.Notes {
					if strings.TrimSpace(n) == "" {
						return errors.New("empty note")
					}
				}
				return nil
			})
			if err != nil {
				return summaryOutput{}, llmOutcome(ctx, err)
			}
			notes = append(notes, out.Notes)
		}
		final["sourceKind"], final["notes"] = "notes", notes
	}
	input, err := json.Marshal(final)
	if err != nil {
		return summaryOutput{}, fmt.Errorf("encode summary input: %w", err)
	}
	out, _, err := llm.Decode(ctx, s.LLM, llm.Request{
		Prompt: summaryPrompt, Profile: llm.Batch, Schema: summarySchema, Input: string(input), Timeout: summaryCallTimeout,
	}, checkSummary)
	if err != nil {
		return summaryOutput{}, llmOutcome(ctx, err)
	}
	out.Summary = cleanLines(out.Summary)
	out.Tags = NormalizeTags(out.Tags, summaryMaxTags)
	return out, nil
}

// checkSummary rejects output the schema cannot express; a failure is
// retried once by the LLM client.
func checkSummary(v summaryOutput) error {
	lines := cleanLines(v.Summary)
	if len(lines) != 3 {
		return errors.New("summary must have 3 lines")
	}
	for _, l := range lines {
		if l == "" || utf8.RuneCountInString(l) > SummaryLineRunes {
			return errors.New("summary line length")
		}
	}
	if len(NormalizeTags(v.Tags, summaryMaxTags)) < summaryMinTags {
		return errors.New("too few distinct tags")
	}
	return nil
}

func cleanLines(in []string) []string {
	out := make([]string, len(in))
	for i, l := range in {
		out[i] = strings.Join(strings.Fields(l), " ")
	}
	return out
}

// NormalizeTag is the canonical tag form: a leading "#" and control
// characters removed, whitespace collapsed, lower case, at most TagMaxRunes
// runes. It returns "" when nothing is left.
func NormalizeTag(raw string) string {
	raw = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	raw = strings.TrimLeft(strings.TrimSpace(raw), "#＃")
	tag := strings.ToLower(strings.Join(strings.Fields(raw), " "))
	if utf8.RuneCountInString(tag) > TagMaxRunes {
		tag = strings.TrimSpace(string([]rune(tag)[:TagMaxRunes]))
	}
	return tag
}

// NormalizeTags normalizes, drops empty and duplicate tags, and keeps at most max.
func NormalizeTags(in []string, max int) []string {
	out := []string{}
	for _, raw := range in {
		t := NormalizeTag(raw)
		if t == "" || slices.Contains(out, t) {
			continue
		}
		out = append(out, t)
		if len(out) == max {
			break
		}
	}
	return out
}

// SplitText cuts text into parts of at most size runes, preferring line
// breaks, and keeps at most max parts (the rest is dropped).
func SplitText(text string, size, max int) []string {
	var parts []string
	var cur strings.Builder
	n := 0
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			parts = append(parts, s)
		}
		cur.Reset()
		n = 0
	}
	for _, line := range strings.Split(text, "\n") {
		for line != "" && len(parts) < max {
			l := utf8.RuneCountInString(line)
			if n > 0 && n+1+l > size {
				flush()
				continue
			}
			if l > size { // a single line longer than a part
				r := []rune(line)
				cur.WriteString(string(r[:size]))
				n = size
				line = string(r[size:])
				flush()
				continue
			}
			if n > 0 {
				cur.WriteByte('\n')
				n++
			}
			cur.WriteString(line)
			n += l
			line = ""
		}
		if len(parts) >= max {
			break
		}
	}
	if len(parts) < max {
		flush()
	}
	return parts
}

// store writes the summary and replaces the work's AI tags in one
// transaction. User tags are never removed or changed: a tag the user already
// has stays theirs.
func (s *AISummaries) store(ctx context.Context, workID, source, model, hash string, out summaryOutput) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	tx, err := s.DB.BeginTx(wctx, nil)
	if err != nil {
		return jobs.Retry(fmt.Errorf("begin summary write: %w", err))
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	q := db.New(tx)
	if _, err := s.youtubeWork(wctx, q, workID); errors.Is(err, ErrWorkNotFound) {
		return jobs.Skip(ReasonWorkNotFound)
	} else if err != nil {
		return jobs.Retry(err)
	}
	summary, err := json.Marshal(out.Summary)
	if err != nil {
		return fmt.Errorf("encode summary: %w", err)
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	now := s.stamp()
	if err := q.UpsertAISummary(wctx, db.UpsertAISummaryParams{
		ID: id, WorkID: workID, Summary: string(summary), Source: source, Model: model,
		PromptVersion: int64(summaryPrompt.Version), InputHash: &hash, Now: now,
	}); err != nil {
		return jobs.Retry(fmt.Errorf("store summary: %w", err))
	}
	if err := q.DeleteAIWorkTags(wctx, workID); err != nil {
		return jobs.Retry(fmt.Errorf("clear ai tags: %w", err))
	}
	for _, name := range out.Tags {
		tagID, err := randomID()
		if err != nil {
			return err
		}
		if err := q.InsertTag(wctx, db.InsertTagParams{ID: tagID, Name: name}); err != nil {
			return jobs.Retry(fmt.Errorf("store tag: %w", err))
		}
		if tagID, err = q.TagIDByName(wctx, name); err != nil {
			return jobs.Retry(fmt.Errorf("load tag: %w", err))
		}
		if err := q.InsertAIWorkTag(wctx, db.InsertAIWorkTagParams{WorkID: workID, TagID: tagID, Now: now}); err != nil {
			return jobs.Retry(fmt.Errorf("store work tag: %w", err))
		}
	}
	if err := tx.Commit(); err != nil {
		return jobs.Retry(fmt.Errorf("commit summary: %w", err))
	}
	return nil
}
