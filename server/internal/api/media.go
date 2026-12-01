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

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"

	"my-library/server/internal/db"
	"my-library/server/internal/library"
)

type searchInput struct {
	Q     string   `query:"q" required:"true" minLength:"1" maxLength:"200" doc:"Text, or a YouTube video URL (resolves that video only)."`
	Types []string `query:"types" enum:"movie,tv,book" doc:"Text-search types, comma separated. Default movie,tv,book."`
}

type searchOutput struct{ Body library.SearchResult }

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
		op.Description = "Searches providers in parallel with a 3s limit each. Providers that fail or have no key are listed in failures; the rest still return items."
	})

	huma.Post(api, "/api/works", func(ctx context.Context, in *registerInput) (*registerOutput, error) {
		reg, err := m.registrar.Register(ctx, in.Body)
		if err != nil {
			return nil, registerError(err)
		}
		out := &registerOutput{Status: http.StatusOK, Body: RegisterResult{Work: reg.Work, Created: reg.Created}}
		if reg.Created {
			out.Status = http.StatusCreated
			out.Body.UndoToken = m.undoToken(reg.Work.ID, reg.CreatedAt)
			if m.wake != nil {
				m.wake()
			}
			m.hub.Publish(WorkEvent{WorkID: reg.Work.ID, Change: "created"})
		}
		return out, nil
	}, func(op *huma.Operation) {
		op.OperationID = "register-work"
		op.Description = "Provider items are fetched again on the server; client metadata, URLs and artwork are never stored. Manual works need no keys. Status defaults to done (finished today) with a rating, else wishlist. Returns 201 for a new work, 200 with the untouched existing work for a duplicate."
		op.Errors = []int{400, 404, 413, 415, 422, 500, 502, 503}
		op.MaxBodyBytes = 32 << 10
	})

	huma.Delete(api, workPath, func(ctx context.Context, in *WorkPathInput) (*struct{}, error) {
		err := m.registrar.Delete(ctx, in.ID)
		switch {
		case errors.Is(err, library.ErrWorkNotFound):
			return nil, huma.Error404NotFound("작품을 찾을 수 없어요.")
		case err != nil:
			return nil, libraryError(err)
		}
		m.hub.Publish(WorkEvent{WorkID: in.ID, Change: "deleted"})
		return nil, nil
	}, func(op *huma.Operation) {
		op.OperationID = "delete-work"
		op.DefaultStatus = http.StatusNoContent
		op.Description = "Deletes a work with its entry, rounds and tags. Artwork files stay (they may be shared)."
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
// hashes, but artwork is behind login, so browsers must not keep it after logout.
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
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "", info.ModTime(), f)
	}
}
