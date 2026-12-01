package api

import (
	"context"
	"database/sql"
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

type reportListOutput struct{ Body library.ReportList }

type reportInput struct {
	Period string `path:"period" pattern:"^[0-9]{4}(-(0[1-9]|1[0-2]))?$" doc:"Calendar month (YYYY-MM) or year (YYYY)."`
}

type reportOutput struct{ Body library.Report }

type generateReportInput struct {
	Body struct {
		Period string `json:"period,omitempty" required:"false" pattern:"^[0-9]{4}(-(0[1-9]|1[0-2]))?$" doc:"YYYY-MM or YYYY. Or send unit, year and month."`
		Unit   string `json:"unit,omitempty" required:"false" enum:"month,year"`
		Year   int    `json:"year,omitempty" required:"false" minimum:"1000" maximum:"9998"`
		Month  int    `json:"month,omitempty" required:"false" minimum:"1" maximum:"12" doc:"Only with unit month."`
	}
}

type generateReportOutput struct{ Body library.GenerateResult }

func registerReports(api huma.API, conn *sql.DB, opts Options) {
	r := opts.Reports
	if r == nil {
		r = &library.Reporter{DB: conn, LLM: opts.LLM, Now: opts.Now}
	}
	huma.Get(api, "/api/ai/reports", func(ctx context.Context, _ *struct{}) (*reportListOutput, error) {
		out, err := r.List(ctx)
		if err != nil {
			return nil, libraryError(err)
		}
		return &reportListOutput{Body: out}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "list-reports"
		op.Description = "Stored monthly and yearly AI reports, newest period first, and whether a report can be made now."
		op.Errors = []int{500}
	})

	huma.Get(api, "/api/ai/reports/{period}", func(ctx context.Context, in *reportInput) (*reportOutput, error) {
		p, err := reportPeriod(in.Period)
		if err != nil {
			return nil, err
		}
		rep, err := r.Get(ctx, p)
		switch {
		case errors.Is(err, library.ErrReportNotFound):
			return nil, huma.Error404NotFound("이 기간의 리포트가 없어요.")
		case err != nil:
			return nil, libraryError(err)
		}
		return &reportOutput{Body: rep}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "get-report"
		op.Description = "One stored report: the SQL statistics snapshot it was written from, the model's sentences and metadata. 404 when none is stored."
		op.Errors = []int{404, 422, 500}
	})

	huma.Post(api, "/api/ai/reports/generate", func(ctx context.Context, in *generateReportInput) (*generateReportOutput, error) {
		p, err := generatePeriod(in.Body.Period, in.Body.Unit, in.Body.Year, in.Body.Month)
		if err != nil {
			return nil, err
		}
		res, err := r.Generate(ctx, p)
		switch {
		case errors.Is(err, library.ErrReportBusy):
			return nil, huma.Error409Conflict("이미 리포트를 만드는 중이에요.")
		case err != nil:
			return nil, libraryError(err)
		}
		return &generateReportOutput{Body: res}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "generate-report"
		op.Description = "Make or remake (다시 만들기) the report of one month or year. SQL computes every number from the rounds finished in the period; " +
			"the batch model only writes headline, persona, summary, highlights and keywords from that snapshot. Stats and sentences are stored together. " +
			"No finished round: state empty and nothing is sent. Disabled or not configured: nothing is sent. One generation at a time (409). Records are never changed."
		op.Errors = []int{409, 413, 415, 422, 500}
		op.MaxBodyBytes = 1 << 10
	})
}

func reportPeriod(label string) (library.Period, error) {
	if len(label) != 4 && len(label) != 7 {
		return library.Period{}, periodError()
	}
	p, err := parsePeriod(label)
	if err != nil {
		return library.Period{}, periodError()
	}
	return p, nil
}

func generatePeriod(label, unit string, year, month int) (library.Period, error) {
	if label != "" {
		if unit != "" || year != 0 || month != 0 {
			return library.Period{}, huma.Error422UnprocessableEntity("period 또는 unit·year·month 중 하나만 보내 주세요.")
		}
		return reportPeriod(label)
	}
	var (
		p   library.Period
		err error
	)
	switch unit {
	case library.PeriodMonth:
		p, err = library.MonthPeriod(year, month)
	case library.PeriodYear:
		if month != 0 {
			return library.Period{}, periodError()
		}
		p, err = library.YearPeriod(year)
	default:
		return library.Period{}, huma.Error422UnprocessableEntity("period 또는 unit·year를 보내 주세요.")
	}
	if err != nil {
		return library.Period{}, periodError()
	}
	return p, nil
}
