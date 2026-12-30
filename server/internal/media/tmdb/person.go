package tmdb

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"my-library/server/internal/media/catalog"
)

// profile is a person in search results or on their own page.
type profile struct {
	ID          int64
	Name        string
	Department  string `json:"known_for_department"`
	ProfilePath string `json:"profile_path"`
	Popularity  float64
	KnownFor    []work `json:"known_for"`
}

func (p profile) person() catalog.Person {
	out := catalog.Person{ID: strconv.FormatInt(p.ID, 10), Name: strings.TrimSpace(p.Name),
		PhotoURLs: artwork("w185", p.ProfilePath), Popularity: p.Popularity}
	switch p.Department {
	case "Directing":
		out.Role = catalog.RoleDirector
	case "Writing":
		out.Role = catalog.RoleWriter
	case "Acting":
		out.Role = catalog.RoleCast
	}
	for _, w := range p.KnownFor {
		if title := cmp.Or(w.Title, w.Name); title != "" {
			out.KnownFor = append(out.KnownFor, title)
		}
	}
	return out
}

// People finds directors, writers and actors by name, in TMDB's order.
func (c *Client) People(ctx context.Context, query string) ([]catalog.Person, error) {
	if strings.TrimSpace(query) == "" {
		return nil, catalog.ErrInvalidInput
	}
	var body struct{ Results []profile }
	if err := c.get(ctx, "/search/person", url.Values{"query": {query}, "include_adult": {"false"}}, &body); err != nil {
		return nil, err
	}
	out := make([]catalog.Person, 0, len(body.Results))
	for _, p := range body.Results {
		if p.ID > 0 && strings.TrimSpace(p.Name) != "" {
			out = append(out, p.person())
		}
	}
	return out, nil
}

// CreditedPerson returns the ID of the person a work lists as name, so that two
// people of the same name are not mixed up. It looks at the credits Detail
// reads names from: directors, creators and the cast, with a season's own cast.
// "" means the work does not list the name.
func (c *Client) CreditedPerson(ctx context.Context, kind, sourceID, name string) (string, error) {
	path, season := "/"+kind+"/"+sourceID, ""
	if series, number, ok := parseSeasonID(sourceID); ok && kind == catalog.TV {
		path, season = "/tv/"+series, fmt.Sprintf("season/%d/credits", number)
	} else if !validKind(kind) || !numericID(sourceID) {
		return "", catalog.ErrInvalidInput
	}
	// Appended answers come back under their own path as the key.
	var body map[string]json.RawMessage
	if err := c.get(ctx, path, url.Values{"append_to_response": {strings.TrimSuffix("credits,"+season, ",")}}, &body); err != nil {
		return "", err
	}
	name = strings.TrimSpace(name)
	var creators []person
	_ = json.Unmarshal(body["created_by"], &creators) // movies have none
	for _, p := range creators {
		if strings.TrimSpace(p.Name) == name {
			return strconv.FormatInt(p.ID, 10), nil
		}
	}
	for _, key := range []string{"credits", season} {
		var list credits
		if json.Unmarshal(body[key], &list) != nil {
			continue
		}
		for _, p := range list.Crew {
			if p.Job == "Director" && strings.TrimSpace(p.Name) == name {
				return strconv.FormatInt(p.ID, 10), nil
			}
		}
		for _, p := range list.Cast {
			if strings.TrimSpace(p.Name) == name {
				return strconv.FormatInt(p.ID, 10), nil
			}
		}
	}
	return "", nil
}

// guestEpisodes is how many episodes make a TV appearance more than a guest
// spot. Talk shows and cameos would otherwise bury an actor's own work.
const guestEpisodes = 3

type personCredit struct {
	work
	MediaType  string `json:"media_type"`
	Adult      bool
	Job        string
	Department string
	Character  string
	Episodes   int64 `json:"episode_count"` // 0 when TMDB does not say
}

func (p personCredit) crewRole() string {
	switch {
	case p.Job == "Director":
		return catalog.RoleDirector
	case p.Job == "Creator":
		return catalog.RoleCreator
	case p.Department == "Writing":
		return catalog.RoleWriter
	}
	return ""
}

func (p personCredit) minor() bool {
	return p.MediaType == catalog.TV && p.Episodes > 0 && p.Episodes < guestEpisodes ||
		strings.Contains(p.Character, "(uncredited)") || strings.Contains(p.Character, "(archive footage)")
}

// Person returns someone with the movies and TV shows they directed, created,
// wrote or appeared in. Each work is listed once, in no useful order.
func (c *Client) Person(ctx context.Context, id string) (catalog.Person, []catalog.Credit, error) {
	if !numericID(id) {
		return catalog.Person{}, nil, catalog.ErrInvalidInput
	}
	var body struct {
		profile
		Credits struct{ Cast, Crew []personCredit } `json:"combined_credits"`
	}
	if err := c.get(ctx, "/person/"+id, url.Values{"append_to_response": {"combined_credits"}}, &body); err != nil {
		return catalog.Person{}, nil, err
	}
	var out []catalog.Credit
	seen := map[string]bool{}
	add := func(p personCredit, role string) {
		if !validKind(p.MediaType) || p.Adult || p.ID <= 0 {
			return
		}
		m := p.metadata(p.MediaType)
		if key := m.Type + ":" + m.SourceID; m.Title != "" && !seen[key] {
			seen[key] = true
			out = append(out, catalog.Credit{Metadata: m, Role: role, AsSelf: role == catalog.RoleCast && strings.HasPrefix(p.Character, "Self")})
		}
	}
	for _, role := range []string{catalog.RoleDirector, catalog.RoleCreator, catalog.RoleWriter} {
		for _, p := range body.Credits.Crew {
			if p.crewRole() == role {
				add(p, role)
			}
		}
	}
	for _, p := range body.Credits.Cast {
		if !p.minor() {
			add(p, catalog.RoleCast)
		}
	}
	return body.person(), out, nil
}
