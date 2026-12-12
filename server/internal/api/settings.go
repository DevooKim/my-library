package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/danielgtaylor/huma/v2"

	"my-library/server/internal/library"
)

type settingsOutput struct {
	Body library.Settings
}

// SettingsPatch changes only the fields that are sent. null is refused (422), not a reset.
type SettingsPatch struct {
	LibraryLayout patchField[string] `json:"libraryLayout" required:"false" enum:"a,b"`
	AlwaysTitles  patchField[bool]   `json:"alwaysTitles" required:"false"`
	GroupSeries   patchField[bool]   `json:"groupSeries" required:"false"`
}

type settingsPatchInput struct {
	Body SettingsPatch
}

func registerSettings(api huma.API, conn *sql.DB, hub *Hub) {
	huma.Get(api, "/api/settings", func(ctx context.Context, _ *struct{}) (*settingsOutput, error) {
		s, err := library.GetSettings(ctx, conn)
		if err != nil {
			return nil, libraryError(err)
		}
		return &settingsOutput{Body: s}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "get-settings"
		op.Description = "Account settings shared by every signed-in device. Defaults (libraryLayout a, alwaysTitles false, groupSeries false) until changed."
		op.Errors = []int{500}
	})

	huma.Patch(api, "/api/settings", func(ctx context.Context, in *settingsPatchInput) (*settingsOutput, error) {
		p := in.Body
		if (p.LibraryLayout.present && p.LibraryLayout.value == nil) || (p.AlwaysTitles.present && p.AlwaysTitles.value == nil) || (p.GroupSeries.present && p.GroupSeries.value == nil) {
			return nil, huma.Error422UnprocessableEntity("설정 값이 올바르지 않아요.")
		}
		s, err := library.UpdateSettings(ctx, conn, library.SettingsEdit{LibraryLayout: p.LibraryLayout.value, AlwaysTitles: p.AlwaysTitles.value, GroupSeries: p.GroupSeries.value})
		if errors.Is(err, library.ErrInvalidSetting) {
			return nil, huma.Error422UnprocessableEntity("설정 값이 올바르지 않아요.")
		}
		if err != nil {
			return nil, libraryError(fmt.Errorf("patch settings: %w", err))
		}
		hub.Publish(WorkEvent{Change: "settings"})
		return &settingsOutput{Body: s}, nil
	}, func(op *huma.Operation) {
		op.OperationID = "patch-settings"
		op.Description = "Changes only the fields sent; omitted fields keep their value. Returns every setting. Other open clients get a settings event."
		op.Errors = []int{400, 413, 415, 422, 500}
		op.MaxBodyBytes = 1 << 10
	})
}
