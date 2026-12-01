// Package youtube resolves YouTube works from supported video URLs.
package youtube

import (
	"net/url"
	"strings"

	"my-library/server/internal/media/catalog"
)

// ParseURL accepts video links, not arbitrary URLs or video IDs.
func ParseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", catalog.ErrInvalidInput
	}
	var id string
	switch strings.ToLower(u.Host) {
	case "youtu.be":
		id = strings.TrimPrefix(u.Path, "/")
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com", "youtube-nocookie.com", "www.youtube-nocookie.com":
		part, tail, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
		switch {
		case u.Path == "/watch" && !strings.HasSuffix(strings.ToLower(u.Host), "youtube-nocookie.com"):
			query, err := url.ParseQuery(u.RawQuery)
			if err == nil && len(query["v"]) == 1 {
				id = query.Get("v")
			}
		case part == "embed", part == "shorts", part == "live":
			id = tail
		}
	}
	if !validID(id) {
		return "", catalog.ErrInvalidInput
	}
	return id, nil
}

func validID(id string) bool {
	if len(id) != 11 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
