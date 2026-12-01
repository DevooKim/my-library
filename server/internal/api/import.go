package api

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/backup"
)

type importInput struct {
	Commit  bool   `query:"commit" doc:"false (default) previews: the import runs and is rolled back. true saves it."`
	RawBody []byte `contentType:"text/csv"`
}

type importOutput struct{ Body backup.ImportReport }

func registerImport(api huma.API, conn *sql.DB, hub *Hub) {
	huma.Register(api, huma.Operation{
		OperationID: "import-csv",
		Method:      "POST",
		Path:        "/api/import.csv",
		Tags:        []string{"backup"},
		Description: "Adds works from a CSV in the export-csv layout (current header or older ones without platform, rounds or cast). " +
			"The body is the file itself, UTF-8 (a BOM is fine), at most 5 MB and 5000 rows. " +
			"Existing works are never changed: a row whose (source, sourceId) exists, or a book whose ISBN exists from any book source, is skipped as a duplicate. " +
			"Invalid rows are skipped with a reason; the rest is saved in one transaction, so an error or a cancelled request saves nothing. " +
			"URLs in the file are stored as text only for the provider's own https domain and never fetched; no artwork or metadata jobs are queued. " +
			"422 rejects the whole file (encoding, header, broken quoting, too many rows).",
		Errors:       []int{400, 413, 415, 422, 500, 503},
		MaxBodyBytes: backup.ImportMaxBytes,
	}, func(ctx context.Context, in *importInput) (*importOutput, error) {
		if conn == nil {
			return nil, huma.Error503ServiceUnavailable("가져오기를 쓸 수 없어요.")
		}
		report, err := backup.ImportCSV(ctx, conn, in.RawBody, in.Commit, time.Now())
		var fileErr *backup.ImportFileError
		switch {
		case errors.As(err, &fileErr):
			return nil, huma.Error422UnprocessableEntity(fileErr.Message)
		case err != nil && ctx.Err() != nil:
			return nil, huma.Error503ServiceUnavailable("가져오기가 취소됐어요. 아무것도 저장하지 않았어요.")
		case err != nil:
			log.Printf("import: %v", err)
			return nil, huma.Error500InternalServerError("가져오지 못했어요. 아무것도 저장하지 않았어요.")
		}
		if report.Committed && report.Added > 0 {
			// One event is enough: every client refetches the whole list on "created".
			hub.Publish(WorkEvent{WorkID: "import", Change: "created"})
		}
		return &importOutput{Body: report}, nil
	})
}
