package api

import (
	"context"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

type homeBannersResponse struct {
	CacheControl string `header:"Cache-Control"`
	Body         library.HomeBannerSet
}

func registerHomeBanners(api huma.API, curator *library.Curator, opts Options) {
	banners := opts.HomeBanners
	if banners == nil {
		loc := opts.BannerLoc
		if loc == nil {
			loc = opts.SuggestionsLoc
		}
		banners = library.NewHomeBanners(curator, opts.Now, loc)
	}
	opts.Hub.onClose(banners.Close)
	huma.Get(api, "/api/home/banners", func(ctx context.Context, _ *struct{}) (*homeBannersResponse, error) {
		out, err := banners.Get(ctx)
		if err != nil {
			return nil, libraryError(err)
		}
		return &homeBannersResponse{CacheControl: "no-store", Body: out}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "list-home-banners"
		op.Description = "Slides for the home banner. Rule-based slides and pre-generated AI captions rotate on six-hour slots."
		op.Errors = []int{401, 500}
	})
}
