package api

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

type statsInput struct {
	Period string `query:"period" required:"true" pattern:"^[0-9]{4}(-(0[1-9]|1[0-2]))?$" doc:"Calendar month (YYYY-MM) or year (YYYY). The server has no default: clients send the viewer's local current month."`
}

type statsOutput struct {
	Body library.Stats
}

// parsePeriod reads YYYY-MM or YYYY (shape already checked by the schema pattern).
func parsePeriod(s string) (library.Period, error) {
	year, err := strconv.Atoi(s[:4])
	if err != nil {
		return library.Period{}, library.ErrInvalidPeriod
	}
	if len(s) == 4 {
		return library.YearPeriod(year)
	}
	month, err := strconv.Atoi(s[5:])
	if err != nil {
		return library.Period{}, library.ErrInvalidPeriod
	}
	return library.MonthPeriod(year, month)
}

func registerStats(api huma.API, conn *sql.DB) {
	stats := &library.StatsReader{DB: conn}
	huma.Get(api, "/api/stats", func(ctx context.Context, in *statsInput) (*statsOutput, error) {
		if len(in.Period) != 4 && len(in.Period) != 7 {
			return nil, periodError()
		}
		p, err := parsePeriod(in.Period)
		if err != nil {
			return nil, periodError()
		}
		out, err := stats.Period(ctx, p)
		switch {
		case errors.Is(err, library.ErrInvalidPeriod):
			return nil, periodError()
		case err != nil:
			return nil, libraryError(err)
		}
		return &statsOutput{Body: out}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "get-stats"
		op.Description = "Statistics of the rounds finished in one month or year (from <= finishedAt < to). " +
			"Counts rounds, not entries: a work watched twice counts twice. Rounds without a finish date are only reported as undatedAllTime."
		op.Errors = []int{422, 500}
	})
}

func periodError() error {
	return huma.Error422UnprocessableEntity("기간은 " + strconv.Itoa(library.MinStatsYear) + "~" + strconv.Itoa(library.MaxStatsYear) + "년의 YYYY-MM 또는 YYYY로 보내 주세요.")
}
