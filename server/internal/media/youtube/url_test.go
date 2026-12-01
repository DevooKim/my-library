package youtube

import (
	"errors"
	"testing"

	"my-library/server/internal/media/catalog"
)

func TestParseURL(t *testing.T) {
	const id = "BMMT97_eSI8"
	for _, raw := range []string{
		"https://youtu.be/" + id + "?si=ignored",
		"https://www.youtube.com/watch?t=30&v=" + id,
		"https://m.youtube.com/shorts/" + id,
		"https://music.youtube.com/watch?v=" + id,
		"https://youtube.com/live/" + id,
		"https://www.youtube-nocookie.com/embed/" + id,
	} {
		if got, err := ParseURL(raw); err != nil || got != id {
			t.Errorf("ParseURL(%q) = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		id, "https://youtu.be.example.test/" + id, "https://person@youtu.be/" + id,
		"https://youtu.be:443/" + id, "https://youtu.be/" + id + "/extra",
		"https://youtube.com/watch?v=" + id + "&v=duplicate", "https://youtu.be/short",
	} {
		if got, err := ParseURL(raw); !errors.Is(err, catalog.ErrInvalidInput) || got != "" {
			t.Errorf("ParseURL(%q) = %q, %v; want invalid input", raw, got, err)
		}
	}
}
