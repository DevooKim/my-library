package api

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"

	"my-library/server/internal/jobs"
)

// WorkEvent tells clients to refetch a work (and lists containing it).
// Events are not replayed: refetch the library after reconnecting.
type WorkEvent struct {
	WorkID string `json:"workId" doc:"Empty for change=platforms and change=settings."`
	Change string `json:"change" enum:"created,deleted,image,metadata,platforms,settings" doc:"settings: account settings changed; workId is empty, refetch /api/settings. image: an artwork job finished; see imageKind and imageStatus. metadata: background TMDB data (cast, streaming providers) was stored; refetch the work. platforms: a streaming provider logo or the provider catalog was stored; workId is empty, refetch /api/platforms and open works."`
	// Set for change=image.
	ImageKind   string `json:"imageKind,omitempty" enum:"poster,backdrop"`
	ImageStatus string `json:"imageStatus,omitempty" enum:"done,failed,skipped" doc:"done means posterUrl/backdropUrl, color and thumbhash are already updated."`
}

const (
	subscriberBuffer = 32
	heartbeat        = 25 * time.Second
	reconnectMillis  = 3000
)

// Hub fans out events to SSE subscribers without ever blocking the publisher.
// A subscriber that falls behind loses events rather than stalling the worker.
type Hub struct {
	mu     sync.Mutex
	subs   map[chan WorkEvent]struct{}
	closed bool
}

func NewHub() *Hub { return &Hub{subs: map[chan WorkEvent]struct{}{}} }

// Publish delivers ev to every subscriber that has room. It is safe on a nil Hub.
func (h *Hub) Publish(ev WorkEvent) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// JobEvent adapts the job queue callback.
func (h *Hub) JobEvent(ev jobs.Event) {
	kind := ""
	switch ev.Kind {
	case jobs.KindImagePoster:
		kind = "poster"
	case jobs.KindImageBackdrop:
		kind = "backdrop"
	case jobs.KindTMDBCast, jobs.KindTMDBWatch:
		if ev.Status == jobs.StatusDone {
			h.Publish(WorkEvent{WorkID: ev.SubjectID, Change: "metadata"})
		}
		return
	case jobs.KindWatchLogo, jobs.KindWatchCatalog:
		// Logos are shared by many works, so there is no single work to name.
		if ev.Status == jobs.StatusDone {
			h.Publish(WorkEvent{Change: "platforms"})
		}
		return
	default:
		return
	}
	h.Publish(WorkEvent{WorkID: ev.SubjectID, Change: "image", ImageKind: kind, ImageStatus: ev.Status})
}

// Close ends every stream so HTTP shutdown does not wait for them.
func (h *Hub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}

func (h *Hub) subscribe() (chan WorkEvent, func()) {
	ch := make(chan WorkEvent, subscriberBuffer)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		close(ch)
		return ch, func() {}
	}
	h.subs[ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
	}
}

func registerEvents(api huma.API, hub *Hub) {
	sse.Register(api, huma.Operation{
		OperationID: "events",
		Method:      http.MethodGet,
		Path:        "/api/events",
		Summary:     "Library change stream",
		Description: "Server-sent `work` events for registrations, undo, artwork jobs, background metadata and provider logos. Comment heartbeats every 25s. Events are not replayed, so refetch after reconnecting.",
	}, map[string]any{"work": WorkEvent{}}, func(ctx context.Context, _ *struct{}, send sse.Sender) {
		if hub == nil {
			return
		}
		events, cancel := hub.subscribe()
		defer cancel()
		if send(sse.Message{Retry: reconnectMillis, Comment: "ready"}) != nil {
			return
		}
		tick := time.NewTicker(heartbeat)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-events:
				if !ok || send.Data(ev) != nil {
					return
				}
			case <-tick.C:
				if send(sse.Message{Comment: "ping"}) != nil {
					return
				}
			}
		}
	})
}
