package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

type searchInput struct {
	Q     string   `query:"q" required:"true" minLength:"1" maxLength:"200" doc:"Text, or a YouTube video URL (resolves that video only)."`
	Types []string `query:"types" enum:"movie,tv,book,person" doc:"Text-search types, comma separated. Default all."`
}

type searchOutput struct{ Body library.SearchResult }

type catalogDetailInput struct {
	Type     string `query:"type" required:"true" enum:"movie,tv,youtube,book"`
	Source   string `query:"source" required:"true" enum:"tmdb,youtube,kakao,naver"`
	SourceID string `query:"sourceId" required:"true" minLength:"1" maxLength:"100"`
}

type catalogDetailOutput struct{ Body library.CatalogDetail }

type personInput struct {
	Type string `query:"type" required:"true" enum:"screen,book" doc:"screen: movies and TV. book: books by an author."`
	Name string `query:"name" required:"true" minLength:"1" maxLength:"200"`
	ID   string `query:"id" pattern:"^[0-9]{0,18}$" doc:"TMDB person ID from a search result."`
	Work string `query:"work" pattern:"^((movie|tv):[0-9]{1,18}(-s[0-9]{1,4})?)?$" doc:"Without an id: the TMDB work that lists the name, as type:sourceId. It tells people of the same name apart."`
}

type personOutput struct{ Body library.PersonWorks }

type seriesOutput struct{ Body library.SeriesResult }

type batchRegisterInput struct{ Body library.BatchRegisterRequest }

type BatchRegisterResult struct {
	Works        []library.Work `json:"works" nullable:"false"`
	CreatedCount int            `json:"createdCount"`
	SkippedCount int            `json:"skippedCount"`
	FailedCount  int            `json:"failedCount"`
}

type batchRegisterOutput struct{ Body BatchRegisterResult }

type setSeriesGroupInput struct{ Body library.SetSeriesGroupRequest }

type seriesKeyPathInput struct {
	SeriesKey string `path:"seriesKey" minLength:"1" maxLength:"64"`
}

type seriesGroupsOutput struct {
	Body struct {
		GroupedSeries []string `json:"groupedSeries" nullable:"false"`
	}
}

type registerInput struct{ Body library.RegisterRequest }

// RegisterResult is the registration response. undoToken is only present for
// a new work; an existing work is returned unchanged with created=false.
type RegisterResult struct {
	Work      library.Work `json:"work"`
	Created   bool         `json:"created"`
	UndoToken string       `json:"undoToken,omitempty" doc:"Pass to undo-registration within 10 minutes, before any edit. Invalid after a server restart."`
}

type registerOutput struct {
	Status int
	Body   RegisterResult
}

// ShareLinkTimeout bounds one from-link request: page read (5s), optional
// LLM (8s), search and registration. A variable for tests.
var ShareLinkTimeout = 25 * time.Second

type shareLinkInput struct{ Body library.ShareLinkRequest }

// ShareLinkResult is the from-link response. matchedBy says how the work was found.
type ShareLinkResult struct {
	Work             library.Work `json:"work"`
	Created          bool         `json:"created"`
	MatchedBy        string       `json:"matchedBy" enum:"youtube,tmdb_url,metadata_fetch,llm_search,text_search,manual" doc:"youtube/tmdb_url: the link named the item. metadata_fetch: the page title matched. llm_search: the AI-normalized title matched. text_search: the given title or share text matched. manual: nothing matched; registered as a manual work keyed by the link, so sharing it again returns the same work."`
	DetectedPlatform *string      `json:"detectedPlatform,omitempty" doc:"Platform recognized from the link's host (or the AI), e.g. 넷플릭스. Stored on a new entry unless platform was given."`
	UndoToken        string       `json:"undoToken,omitempty" doc:"As in register-work: only for a new work."`
}

type shareLinkOutput struct {
	Status int
	Body   ShareLinkResult
}

type undoInput struct {
	WorkPathInput
	Body struct {
		UndoToken string `json:"undoToken" minLength:"1" maxLength:"128"`
	}
}

type platformsOutput struct {
	Body struct {
		Platforms []library.Platform `json:"platforms" nullable:"false"`
	}
}

type refreshOutput struct {
	Body struct {
		Work          library.Work `json:"work"`
		Changed       []string     `json:"changed" nullable:"false" doc:"Fields that changed: title, originalTitle, creators, releaseDate, runtimeMin, episodeCount, episodeRuntime, durationSec, pageCount, description, url, genres, cast. Empty when the provider had nothing new."`
		ArtworkQueued bool         `json:"artworkQueued" doc:"An image download was queued for a missing poster or backdrop."`
	}
}

type mediaRoutes struct {
	registrar *library.Registrar
	providers library.Providers
	hub       *Hub
	wake      func()
	secret    []byte
}

func registerMedia(api huma.API, conn *sql.DB, opts Options) {
	m := &mediaRoutes{
		registrar: &library.Registrar{DB: conn, Providers: opts.Providers},
		providers: opts.Providers, hub: opts.Hub, wake: opts.Wake, secret: make([]byte, 32),
	}
	if _, err := rand.Read(m.secret); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	queries := db.New(conn)

	huma.Get(api, "/api/platforms", func(ctx context.Context, _ *struct{}) (*platformsOutput, error) {
		list, err := library.Platforms(ctx, queries)
		if err != nil {
			return nil, libraryError(err)
		}
		out := &platformsOutput{}
		out.Body.Platforms = list
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "list-platforms"
		op.Description = "The fixed choices for where a work was watched, in display order. name is the value stored in platform. logoUrl is a locally stored TMDB logo (data by JustWatch) once downloaded; theater has an icon instead."
		op.Errors = []int{500}
	})

	huma.Get(api, "/api/search", func(ctx context.Context, in *searchInput) (*searchOutput, error) {
		res, err := library.Search(ctx, queries, m.providers, in.Q, in.Types)
		if err != nil {
			return nil, libraryError(err)
		}
		return &searchOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "search"
		op.Description = "Searches providers in parallel with a 3s limit each. Providers that fail or have no key are listed in failures; the rest still return items. people are directors, writers, actors and authors of that name; list their works with catalog-person."
	})

	huma.Get(api, "/api/catalog/detail", func(ctx context.Context, in *catalogDetailInput) (*catalogDetailOutput, error) {
		detail, err := m.registrar.CatalogDetail(ctx, in.Type, in.Source, in.SourceID)
		if err != nil {
			return nil, registerError(err)
		}
		return &catalogDetailOutput{Body: detail}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "catalog-detail"
		op.Description = "Reads a stored detail if one exists (even if removed), otherwise reads provider metadata without adding a work."
		op.Errors = []int{400, 404, 422, 502, 503}
	})

	huma.Get(api, "/api/catalog/person", func(ctx context.Context, in *personInput) (*personOutput, error) {
		res, err := library.ListPersonWorks(ctx, queries, m.providers, library.PersonRef{Type: in.Type, Name: in.Name, ID: in.ID, Work: in.Work})
		if err != nil {
			return nil, registerError(err)
		}
		return &personOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "catalog-person"
		op.Description = "Lists what a director, writer, actor or author made or appeared in, best known first, with workId on works in the library (for a TV show, the season added last). TV guest spots of one or two episodes are left out. Nobody found is an empty list, not an error."
		op.Errors = []int{404, 422, 500, 502, 503}
	})

	huma.Get(api, "/api/catalog/series", func(ctx context.Context, in *catalogDetailInput) (*seriesOutput, error) {
		res, err := library.SeriesForCatalog(ctx, queries, m.providers, in.Type, in.Source, in.SourceID)
		if err != nil {
			return nil, libraryError(err)
		}
		return &seriesOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "catalog-series"
		op.Description = "Lists the ordered parts (TV seasons or TMDB movie collection) of a catalog item, marked with library membership when already saved."
		op.Errors = []int{400, 422, 500}
	})

	huma.Get(api, workPath+"/series", func(ctx context.Context, in *WorkPathInput) (*seriesOutput, error) {
		res, err := library.SeriesForWork(ctx, queries, m.providers, in.ID)
		switch {
		case errors.Is(err, library.ErrWorkNotFound):
			return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
		case err != nil:
			return nil, libraryError(err)
		}
		return &seriesOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "work-series"
		op.Description = "Lists the ordered parts (TV seasons or TMDB movie collection) of a saved work, with library membership for each part."
		op.Errors = []int{404, 500}
	})

	huma.Put(api, "/api/series/groups", func(ctx context.Context, in *setSeriesGroupInput) (*seriesGroupsOutput, error) {
		grouped, updated, err := library.SetSeriesGroup(ctx, conn, in.Body)
		if errors.Is(err, library.ErrInvalidSetting) {
			return nil, huma.Error422UnprocessableEntity("시리즈 정보가 올바르지 않아요.")
		}
		if err != nil {
			return nil, libraryError(err)
		}
		m.hub.Publish(WorkEvent{Change: "settings"})
		for _, wid := range updated {
			m.hub.Publish(WorkEvent{WorkID: wid, Change: "metadata"})
		}
		out := &seriesGroupsOutput{}
		out.Body.GroupedSeries = grouped
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "set-series-group"
		op.Description = "Marks one series to be collapsed into a single card in home and library, backfilling series metadata on listed works. " +
			"A manual:<uuid> key makes or replaces a series put together by hand: workIds is all of its works, and a work leaves the manual series it was in."
		op.Errors = []int{400, 422, 500}
	})

	huma.Delete(api, "/api/series/groups/{seriesKey}", func(ctx context.Context, in *seriesKeyPathInput) (*seriesGroupsOutput, error) {
		grouped, updated, err := library.DeleteSeriesGroup(ctx, conn, in.SeriesKey)
		if errors.Is(err, library.ErrInvalidSetting) {
			return nil, huma.Error422UnprocessableEntity("시리즈 정보가 올바르지 않아요.")
		}
		if err != nil {
			return nil, libraryError(err)
		}
		m.hub.Publish(WorkEvent{Change: "settings"})
		for _, wid := range updated {
			m.hub.Publish(WorkEvent{WorkID: wid, Change: "metadata"})
		}
		out := &seriesGroupsOutput{}
		out.Body.GroupedSeries = grouped
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "delete-series-group"
		op.Description = "Stops collapsing one series into a single card in home and library. A manual series is taken apart; its works go back to the series TMDB has for them, if any."
		op.Errors = []int{422, 500}
	})

	huma.Post(api, "/api/works/batch", func(ctx context.Context, in *batchRegisterInput) (*batchRegisterOutput, error) {
		res, err := m.registrar.BatchRegister(ctx, in.Body)
		if err != nil {
			return nil, registerError(err)
		}
		works := make([]library.Work, 0, len(res.Registrations))
		for _, reg := range res.Registrations {
			m.created(reg)
			works = append(works, reg.Work)
		}
		return &batchRegisterOutput{Body: BatchRegisterResult{
			Works:        works,
			CreatedCount: res.CreatedCount,
			SkippedCount: res.SkippedCount,
			FailedCount:  res.FailedCount,
		}}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "batch-register-works"
		op.Description = "Registers up to 30 provider items at once (e.g. every season or movie in a series). Already-active items are kept unchanged."
		op.Errors = []int{400, 413, 415, 422, 500}
		op.MaxBodyBytes = 64 << 10
	})

	huma.Post(api, "/api/works", func(ctx context.Context, in *registerInput) (*registerOutput, error) {
		reg, err := m.registrar.Register(ctx, in.Body)
		if err != nil {
			return nil, registerError(err)
		}
		out := &registerOutput{Status: http.StatusOK, Body: RegisterResult{Work: reg.Work, Created: reg.Created}}
		out.Status, out.Body.UndoToken = m.created(reg)
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "register-work"
		op.Description = "Provider items are fetched again on the server; client metadata, URLs and artwork are never stored. Manual works need no keys. Status defaults to done (finished today) with a rating, else wishlist. Returns 201 for a new work, 200 for an active duplicate (unchanged) or a restored work (prior record kept)."
		op.Errors = []int{400, 404, 413, 415, 422, 500, 502, 503}
		op.MaxBodyBytes = 32 << 10
	})

	links := &library.ShareLinks{Registrar: m.registrar, Providers: opts.Providers, Fetcher: opts.LinkFetcher, LLM: opts.LLM}
	huma.Post(api, "/api/works/from-link", func(ctx context.Context, in *shareLinkInput) (*shareLinkOutput, error) {
		ctx, cancel := context.WithTimeout(ctx, ShareLinkTimeout)
		defer cancel()
		res, err := links.Register(ctx, in.Body)
		if errors.Is(err, library.ErrShareLinkUnresolved) {
			return nil, huma.Error422UnprocessableEntity("작품 제목이나 링크를 찾지 못했어요. 제목을 함께 보내 주세요.")
		}
		if err != nil {
			return nil, registerError(err)
		}
		out := &shareLinkOutput{Body: ShareLinkResult{Work: res.Work, Created: res.Created, MatchedBy: res.MatchedBy, DetectedPlatform: res.DetectedPlatform}}
		out.Status, out.Body.UndoToken = m.created(res.Registration)
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "register-from-link"
		op.Tags = []string{"share"}
		op.Description = "For share sheets and scripts (session cookie or Authorization: Bearer API_TOKEN). Send url or input (share text with a link), optionally title and the register-work record fields. " +
			"YouTube and themoviedb.org movie/tv/season links register that item directly. Other links: the platform comes from the host (netflix, tving, coupangplay, wavve, disneyplus, watcha, tv.apple.com); " +
			"allowlisted HTTPS pages are read for their title (5s, 128KB, public IPs only); with AI on, the fast model may normalize the title; then the regular movie/TV search picks a match. " +
			"Without a match it registers a manual work keyed by the link, so the same link returns the same work. 201 new, 200 existing (unchanged). 422 when no title can be found."
		op.Errors = []int{401, 413, 415, 422, 429, 500, 502, 503}
		op.MaxBodyBytes = 16 << 10
	})

	huma.Delete(api, workPath, func(ctx context.Context, in *WorkPathInput) (*struct{}, error) {
		err := m.registrar.Delete(ctx, in.ID)
		switch {
		case errors.Is(err, library.ErrWorkNotFound):
			return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
		case err != nil:
			return nil, libraryError(err)
		}
		m.hub.Publish(WorkEvent{WorkID: in.ID, Change: "membership"})
		return nil, nil
	}, func(op *huma.Operation) {
		op.OperationID = "delete-work"
		op.DefaultStatus = http.StatusNoContent
		op.Description = "Removes a work from the library without discarding its details, entry, rounds or tags."
		op.Errors = []int{404, 500}
	})

	huma.Post(api, workPath+"/undo-registration", func(ctx context.Context, in *undoInput) (*struct{}, error) {
		err := m.registrar.Undo(ctx, in.ID, func(createdAt string) bool {
			want := m.undoToken(in.ID, createdAt)
			return hmac.Equal([]byte(want), []byte(in.Body.UndoToken))
		})
		switch {
		case errors.Is(err, library.ErrWorkNotFound):
			return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
		case errors.Is(err, library.ErrUndoRefused):
			return nil, huma.Error409Conflict("이미 되돌릴 수 없어요.")
		case err != nil:
			return nil, libraryError(err)
		}
		m.hub.Publish(WorkEvent{WorkID: in.ID, Change: "deleted"})
		return nil, nil
	}, func(op *huma.Operation) {
		op.OperationID = "undo-registration"
		op.DefaultStatus = http.StatusNoContent
		op.Description = "Deletes a work created by register-work, only with its undoToken, within 10 minutes and before the entry was edited. Existing works are never deleted."
		op.Errors = []int{400, 404, 409, 413, 415, 422, 500}
		op.MaxBodyBytes = 1 << 10
	})

	refresher := &library.Refresher{DB: conn, Providers: opts.Providers}
	huma.Post(api, workPath+"/metadata-refresh", func(ctx context.Context, in *WorkPathInput) (*refreshOutput, error) {
		res, err := refresher.Refresh(ctx, in.ID)
		switch {
		case errors.Is(err, library.ErrWorkNotFound):
			return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
		case errors.Is(err, library.ErrRefreshUnsupported):
			return nil, huma.Error422UnprocessableEntity("직접 등록했거나 지금 연결되지 않은 출처의 작품이라 새로 받을 수 없어요.")
		case errors.Is(err, library.ErrProviderMissing):
			return nil, huma.Error503ServiceUnavailable("이 공급자는 아직 연결되지 않았어요.")
		case errors.Is(err, library.ErrProviderNotFound):
			return nil, huma.Error502BadGateway("공급자에서 이 작품을 찾지 못했어요. 저장된 정보는 그대로예요.")
		case errors.Is(err, library.ErrProviderFailed):
			log.Printf("metadata refresh: %v", err)
			return nil, huma.Error502BadGateway("작품 정보를 받지 못했어요. 저장된 정보는 그대로예요.")
		case err != nil:
			return nil, libraryError(err)
		}
		if res.ArtworkQueued && m.wake != nil {
			m.wake()
		}
		if len(res.Changed) > 0 || res.ArtworkQueued {
			m.hub.Publish(WorkEvent{WorkID: in.ID, Change: "metadata"})
		}
		out := &refreshOutput{}
		out.Body.Work, out.Body.Changed, out.Body.ArtworkQueued = res.Work, res.Changed, res.ArtworkQueued
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "refresh-work-metadata"
		op.Description = "Asks the work's own provider again by its stored source and sourceId (TMDB movie/TV including seasons and older series IDs, YouTube, Kakao/Naver books) and merges the answer into the work's provider metadata. " +
			"Empty provider fields keep the stored value. The entry, rounds, tags, stored artwork, color, streaming providers and queued image jobs are never changed; artwork is queued only for an empty slot without a pending job. " +
			"On 404/422/502/503 nothing is written. 422: manual or unsupported source. 502: provider failed, timed out (8s) or no longer has the item. 503: provider not configured."
		op.Errors = []int{404, 422, 500, 502, 503}
	})
}

// created reports a registration's status code and undo token, and announces
// a new work to the job worker and the event stream.
func (m *mediaRoutes) created(reg library.Registration) (int, string) {
	if !reg.Created {
		if reg.Restored {
			m.hub.Publish(WorkEvent{WorkID: reg.Work.ID, Change: "membership"})
		}
		return http.StatusOK, ""
	}
	if m.wake != nil {
		m.wake()
	}
	m.hub.Publish(WorkEvent{WorkID: reg.Work.ID, Change: "created"})
	return http.StatusCreated, m.undoToken(reg.Work.ID, reg.CreatedAt)
}

func (m *mediaRoutes) undoToken(id, createdAt string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(id + "\n" + createdAt))
	return hex.EncodeToString(mac.Sum(nil))
}

func registerError(err error) error {
	switch {
	case errors.Is(err, library.ErrInvalidRegistration):
		return huma.Error422UnprocessableEntity("등록할 수 없는 요청이에요.")
	case errors.Is(err, library.ErrProviderMissing):
		return huma.Error503ServiceUnavailable("이 공급자는 아직 연결되지 않았어요. 직접 입력해 주세요.")
	case errors.Is(err, library.ErrProviderNotFound):
		return huma.Error404NotFound("작품 정보를 찾지 못했어요.")
	case errors.Is(err, library.ErrProviderFailed):
		log.Printf("register: %v", err)
		return huma.Error502BadGateway("작품 정보를 받지 못했어요. 잠시 뒤 다시 시도해 주세요.")
	default:
		return libraryError(err)
	}
}

// serveImage serves one stored artwork file read-only. Names are content
// serveImage serves content-addressed artwork stored under DATA_DIR/images.
// Filenames are SHA-256 hashes, so authenticated responses can be cached privately
// as immutable while unauthenticated requests are still rejected with no-store.
func serveImage(dataDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name, ok := library.ImageName("images/" + chi.URLParam(r, "name"))
		if !ok || dataDir == "" {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(filepath.Join(dataDir, "images", name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		w.Header().Set("ETag", `"`+name+`"`)
		http.ServeContent(w, r, "", info.ModTime(), f)
	}
}
