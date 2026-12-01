package api

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/backup"
)

type exportJSONOutput struct {
	ContentDisposition string `header:"Content-Disposition"`
	Body               backup.Export
}

type exportCSVOutput struct {
	ContentType        string `header:"Content-Type"`
	ContentDisposition string `header:"Content-Disposition"`
	Body               []byte
}

func attachment(name string) string { return `attachment; filename="` + name + `"` }

func registerBackup(api huma.API, conn *sql.DB, dataDir string) {
	writer := backup.NewWriter(conn, dataDir)
	stamp := func() string { return time.Now().Format("20060102-150405") }

	huma.Register(api, huma.Operation{
		OperationID: "backup",
		Method:      http.MethodGet,
		Path:        "/api/backup",
		Tags:        []string{"backup"},
		Description: "ZIP with manifest.json, a VACUUM INTO snapshot (library.db) and the images it references. Built completely before sending. 409 while another backup runs. Restore with `my-library restore <zip>` into an empty DATA_DIR.",
		Errors:      []int{401, 409, 500},
		Responses: map[string]*huma.Response{"200": {
			Description: "Backup archive",
			Content:     map[string]*huma.MediaType{"application/zip": {Schema: &huma.Schema{Type: "string", Format: "binary"}}},
		}},
	}, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		if conn == nil || dataDir == "" {
			return nil, huma.Error503ServiceUnavailable("백업을 쓸 수 없어요.")
		}
		archive, err := writer.Create(ctx)
		switch {
		case errors.Is(err, backup.ErrBusy):
			return nil, huma.Error409Conflict("다른 백업을 만드는 중이에요.")
		case err != nil:
			log.Printf("backup: %v", err)
			return nil, huma.Error500InternalServerError("백업을 만들지 못했어요.")
		}
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			defer archive.Close()
			hctx.SetHeader("Content-Type", "application/zip")
			hctx.SetHeader("Content-Length", strconv.FormatInt(archive.Size, 10))
			hctx.SetHeader("Content-Disposition", attachment(archive.Name))
			hctx.SetHeader("Cache-Control", "no-store")
			hctx.SetStatus(http.StatusOK)
			if _, err := io.Copy(hctx.BodyWriter(), archive.File); err != nil {
				log.Printf("backup: send: %v", err)
			}
		}}, nil
	})

	huma.Get(api, "/api/export.json", func(ctx context.Context, _ *struct{}) (*exportJSONOutput, error) {
		if conn == nil {
			return nil, huma.Error503ServiceUnavailable("내보내기를 쓸 수 없어요.")
		}
		ex, err := backup.ReadExport(ctx, conn, time.Now())
		if err != nil {
			return nil, libraryError(err)
		}
		return &exportJSONOutput{ContentDisposition: attachment("my-library-" + stamp() + ".json"), Body: ex}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "export-json"
		op.Tags = []string{"backup"}
		op.Description = "Human-readable JSON of every work with its record and tags. Not a restore format; use /api/backup for that."
	})

	huma.Register(api, huma.Operation{
		OperationID: "export-csv",
		Method:      http.MethodGet,
		Path:        "/api/export.csv",
		Tags:        []string{"backup"},
		Description: "UTF-8 CSV with BOM, one row per work. rating is half stars 1-10, stars is rating/2. Text cells starting with = + - @ are prefixed with an apostrophe.",
		Errors:      []int{401, 500},
		Responses: map[string]*huma.Response{"200": {
			Description: "CSV export",
			Content:     map[string]*huma.MediaType{"text/csv": {Schema: &huma.Schema{Type: "string"}}},
		}},
	}, func(ctx context.Context, _ *struct{}) (*exportCSVOutput, error) {
		if conn == nil {
			return nil, huma.Error503ServiceUnavailable("내보내기를 쓸 수 없어요.")
		}
		ex, err := backup.ReadExport(ctx, conn, time.Now())
		if err != nil {
			return nil, libraryError(err)
		}
		var buf bytes.Buffer
		if err := backup.WriteCSV(&buf, ex); err != nil {
			return nil, libraryError(err)
		}
		return &exportCSVOutput{
			ContentType:        "text/csv; charset=utf-8",
			ContentDisposition: attachment("my-library-" + stamp() + ".csv"),
			Body:               buf.Bytes(),
		}, nil
	})
}
