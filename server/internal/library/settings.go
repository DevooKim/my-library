package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"my-library/server/internal/db"
)

// Library "전체" tab layouts. Anything else reads as the default A.
const (
	LayoutA = "a" // 16:9 landscape cards
	LayoutB = "b" // justified gallery wall
)

// Settings are the single user's account settings, shared by every device.
type Settings struct {
	LibraryLayout string `json:"libraryLayout" enum:"a,b" doc:"Library \"전체\" tab: a = landscape cards (default), b = gallery wall."`
	AlwaysTitles  bool   `json:"alwaysTitles" doc:"Show titles under every card, not only on hover."`
	GroupSeries   bool   `json:"groupSeries" doc:"Collapse works from the same series into one card in home shelves and the library."`
}

// DefaultSettings apply until the user changes something.
func DefaultSettings() Settings { return Settings{LibraryLayout: LayoutA} }

// SettingsEdit changes only the fields that are set.
type SettingsEdit struct {
	LibraryLayout *string
	AlwaysTitles  *bool
	GroupSeries   *bool
}

var ErrInvalidSetting = errors.New("invalid setting")

func settingsFrom(layout string, titles, groupSeries int64) Settings {
	s := DefaultSettings()
	// The table only accepts known values; still, nothing unknown may turn into B.
	if layout == LayoutB {
		s.LibraryLayout = LayoutB
	}
	s.AlwaysTitles = titles == 1
	s.GroupSeries = groupSeries == 1
	return s
}

func optBoolInt(b *bool) *int64 {
	if b == nil {
		return nil
	}
	v := int64(0)
	if *b {
		v = 1
	}
	return &v
}

// GetSettings returns the stored settings, or the defaults when none were saved.
func GetSettings(ctx context.Context, conn *sql.DB) (Settings, error) {
	row, err := db.New(conn).GetSettings(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings(), nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("get settings: %w", err)
	}
	return settingsFrom(row.LibraryLayout, row.AlwaysTitles, row.GroupSeries), nil
}

// UpdateSettings applies edit in one transaction. Fields left nil keep their value, so two
// devices changing different settings never overwrite each other.
func UpdateSettings(ctx context.Context, conn *sql.DB, edit SettingsEdit) (Settings, error) {
	if edit.LibraryLayout != nil && *edit.LibraryLayout != LayoutA && *edit.LibraryLayout != LayoutB {
		return Settings{}, fmt.Errorf("%w: libraryLayout %q", ErrInvalidSetting, *edit.LibraryLayout)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, fmt.Errorf("begin settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := db.New(tx)
	if err := q.EnsureSettings(ctx); err != nil {
		return Settings{}, fmt.Errorf("ensure settings: %w", err)
	}
	row, err := q.UpdateSettings(ctx, db.UpdateSettingsParams{
		LibraryLayout: edit.LibraryLayout,
		AlwaysTitles:  optBoolInt(edit.AlwaysTitles),
		GroupSeries:   optBoolInt(edit.GroupSeries),
		UpdatedAt:     time.Now().UTC().Format(db.TimestampLayout),
	})
	if err != nil {
		return Settings{}, fmt.Errorf("update settings: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, fmt.Errorf("commit settings: %w", err)
	}
	return settingsFrom(row.LibraryLayout, row.AlwaysTitles, row.GroupSeries), nil
}
