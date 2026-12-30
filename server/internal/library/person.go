package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"my-library/server/internal/db"
	"my-library/server/internal/media/catalog"
)

// PersonClient is an optional extension of Screen for the people behind movies and TV.
type PersonClient interface {
	People(ctx context.Context, query string) ([]catalog.Person, error)
	CreditedPerson(ctx context.Context, kind, sourceID, name string) (string, error)
	Person(ctx context.Context, id string) (catalog.Person, []catalog.Credit, error)
}

// AuthorClient is an optional extension of BookClient for the books of one author.
type AuthorClient interface {
	ByAuthor(ctx context.Context, name string) (books []catalog.SearchResult, more bool, err error)
}

// Where a person's works are listed: movies and TV on TMDB, or books.
const (
	PersonScreen = "screen"
	PersonBook   = "book"
)

// personType is the search type for people, next to SearchTypes.
const personType = "person"

// PersonItem is someone a search found. Their works are at /api/catalog/person.
type PersonItem struct {
	Type       string   `json:"type" enum:"screen,book" doc:"screen: credited on movies and TV (TMDB). book: author of books."`
	Name       string   `json:"name"`
	ID         string   `json:"id,omitempty" doc:"TMDB person ID. Authors have none and go by name."`
	Role       string   `json:"role,omitempty" enum:"director,creator,writer,cast" doc:"What they are known for on screen."`
	PreviewURL *string  `json:"previewUrl,omitempty"`
	KnownFor   []string `json:"knownFor" nullable:"false" doc:"Up to three titles."`
}

// PersonWork is one work of a person.
type PersonWork struct {
	SearchItem
	Role string `json:"role" enum:"director,creator,writer,cast" doc:"The most telling thing they did in it."`
}

// PersonWorks lists the works of one person, best known first.
type PersonWorks struct {
	Name       string       `json:"name"`
	Role       string       `json:"role,omitempty" enum:"director,creator,writer,cast"`
	PreviewURL *string      `json:"previewUrl,omitempty"`
	Items      []PersonWork `json:"items" nullable:"false"`
	More       bool         `json:"more" doc:"There are more than are listed."`
}

// PersonRef says whose works to list. ID is a TMDB person ID from a search.
// Work is the TMDB movie or TV item that lists the name ("movie:496243",
// "tv:93405-s2"), which tells two people of the same name apart.
type PersonRef struct{ Type, Name, ID, Work string }

// How well known (TMDB popularity) someone has to be to show up in a search.
const (
	namedPopular = 0.1 // of exactly the searched name
	otherPopular = 2   // found by part of the name or by another name
	firstPopular = 1   // of exactly the searched name, to go before the works

	maxPeople      = 4
	maxPersonWorks = 100
)

// searchPeople finds the people a query may mean, and whether it more likely
// means the first of them than a title. A failure only leaves people out:
// movies, TV and books ask the same providers and report theirs.
func searchPeople(ctx context.Context, p Providers, query string) (out []PersonItem, first bool) {
	var people []catalog.Person
	var books []catalog.SearchResult
	var wg sync.WaitGroup
	wg.Go(func() {
		if pc, ok := p.Screen.(PersonClient); ok {
			cctx, cancel := context.WithTimeout(ctx, ProviderTimeout)
			defer cancel()
			people, _ = pc.People(cctx, query)
		}
	})
	wg.Go(func() { books, _, _ = byAuthor(ctx, p, query) })
	wg.Wait()

	m := newMatcher(query)
	type found struct {
		PersonItem
		popularity float64
		first      bool
	}
	var list []found
	add := func(item PersonItem, popularity float64) {
		named := m.same(item.Name)
		if popularity >= otherPopular || named && popularity >= namedPopular {
			list = append(list, found{item, popularity, named && popularity >= firstPopular})
		}
	}
	for _, person := range people {
		add(PersonItem{Type: PersonScreen, Name: person.Name, ID: person.ID, Role: person.Role,
			PreviewURL: previewURL(person.PhotoURLs), KnownFor: nonNil(person.KnownFor)}, person.Popularity)
	}
	if len(books) > 0 {
		// The author's own spelling, not the query's: works in the library are matched by it.
		author := PersonItem{Type: PersonBook, Name: books[0].Creators[slices.IndexFunc(books[0].Creators, m.same)]}
		for _, b := range books {
			if title := bookTitle(b.Title); len(author.KnownFor) < 3 && !slices.Contains(author.KnownFor, title) {
				author.KnownFor = append(author.KnownFor, title)
			}
		}
		// Kakao does not say how well known an author is, and many titles start like the pen name of
		// one ("아이언"). A name TMDB has too is known well enough to go first.
		popularity := namedPopular
		if slices.ContainsFunc(people, func(person catalog.Person) bool { return m.same(person.Name) }) {
			popularity = firstPopular
		}
		add(author, popularity)
	}
	slices.SortStableFunc(list, func(a, b found) int {
		return cmp.Or(boolInt(b.first)-boolInt(a.first), cmp.Compare(b.popularity, a.popularity))
	})
	list = list[:min(maxPeople, len(list))]
	for _, f := range list {
		out = append(out, f.PersonItem)
	}
	return out, len(list) > 0 && list[0].first
}

// bookTitle is a title without the edition notes in brackets after it.
func bookTitle(title string) string {
	short, _, _ := strings.Cut(title, "(")
	return cmp.Or(strings.TrimSpace(short), title)
}

// ListPersonWorks lists what a person made or appeared in, marked with the
// works already in the library. Someone the provider does not know has no items.
func ListPersonWorks(ctx context.Context, q *db.Queries, p Providers, ref PersonRef) (PersonWorks, error) {
	if ref.Type == PersonBook {
		return authorWorks(ctx, q, p, ref.Name)
	}
	pc, ok := p.Screen.(PersonClient)
	if !ok {
		return PersonWorks{}, ErrProviderMissing
	}
	cctx, cancel := context.WithTimeout(ctx, RegisterTimeout)
	defer cancel()
	id := ref.ID
	if kind, item, ok := strings.Cut(ref.Work, ":"); ok && id == "" {
		// A work TMDB no longer has, or lists with another spelling, leaves the name alone to go by.
		var err error
		if id, err = pc.CreditedPerson(cctx, kind, item, ref.Name); err != nil && !errors.Is(err, catalog.ErrNotFound) {
			return PersonWorks{}, providerErr(err)
		}
	}
	if id == "" {
		people, err := pc.People(cctx, ref.Name)
		if err != nil {
			return PersonWorks{}, providerErr(err)
		}
		if len(people) == 0 {
			return PersonWorks{Name: ref.Name, Items: []PersonWork{}}, nil
		}
		id = people[0].ID
	}
	person, credits, err := pc.Person(cctx, id)
	if err != nil {
		return PersonWorks{}, providerErr(err)
	}
	slices.SortStableFunc(credits, func(a, b catalog.Credit) int { return cmp.Compare(prominence(b), prominence(a)) })
	out := PersonWorks{Name: person.Name, Role: person.Role, PreviewURL: previewURL(person.PhotoURLs), More: len(credits) > maxPersonWorks}
	credits = credits[:min(maxPersonWorks, len(credits))]
	items := make([]SearchItem, len(credits))
	for i, c := range credits {
		items[i] = toItem(c.Metadata)
		items[i].Description = nil
	}
	if err := markExisting(ctx, q, items); err != nil {
		return PersonWorks{}, err
	}
	if err := markSeasons(ctx, q, items); err != nil {
		return PersonWorks{}, err
	}
	out.Items = make([]PersonWork, len(items))
	for i, it := range items {
		out.Items[i] = PersonWork{SearchItem: it, Role: credits[i].Role}
	}
	return out, nil
}

// prominence orders a person's works. A show someone hosts or visits is often
// better known than their own work, so it has to be far better known to go first.
func prominence(c catalog.Credit) float64 {
	if c.AsSelf {
		return fame(c.Metadata) - 4
	}
	return fame(c.Metadata)
}

// markSeasons fills WorkID for whole series of which a season is in the library.
func markSeasons(ctx context.Context, q *db.Queries, items []SearchItem) error {
	rows, err := q.ListTVSources(ctx)
	if err != nil {
		return fmt.Errorf("list TV works: %w", err)
	}
	recorded := make(map[string]string, len(rows))
	for _, r := range rows {
		if series, ok := tvSeriesRoot(providerSourceID(catalog.TV, catalog.TMDB, r.SourceID)); ok {
			recorded[series] = r.ID
		}
	}
	for i := range items {
		if id, ok := recorded[items[i].SourceID]; ok && items[i].Type == catalog.TV && items[i].WorkID == nil {
			items[i].WorkID = &id
		}
	}
	return nil
}

// byAuthor lists the books written by name with the first provider that can.
func byAuthor(ctx context.Context, p Providers, name string) ([]catalog.SearchResult, bool, error) {
	err := catalog.ErrNotConfigured
	m := newMatcher(name)
	for _, b := range p.Books {
		client, ok := b.Client.(AuthorClient)
		if !ok {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, ProviderTimeout)
		books, more, failed := client.ByAuthor(cctx, name)
		cancel()
		if failed != nil {
			err = failed
			continue
		}
		return slices.DeleteFunc(books, func(b catalog.SearchResult) bool { return !slices.ContainsFunc(b.Creators, m.same) }), more, nil
	}
	return nil, false, err
}

func authorWorks(ctx context.Context, q *db.Queries, p Providers, name string) (PersonWorks, error) {
	books, more, err := byAuthor(ctx, p, name)
	if err != nil {
		return PersonWorks{}, providerErr(err)
	}
	items := make([]SearchItem, len(books))
	for i, b := range books {
		items[i] = toItem(b)
		items[i].Description = nil
	}
	if err := markExisting(ctx, q, items); err != nil {
		return PersonWorks{}, err
	}
	out := PersonWorks{Name: name, Items: []PersonWork{}, More: more}
	// One edition of each book, the recorded one if there is.
	at := map[string]int{}
	for _, it := range items {
		key := string(fold(bookTitle(it.Title)).runes)
		i, dup := at[key]
		switch {
		case !dup:
			at[key] = len(out.Items)
			out.Items = append(out.Items, PersonWork{SearchItem: it, Role: catalog.RoleWriter})
		case out.Items[i].WorkID == nil && it.WorkID != nil:
			out.Items[i].SearchItem = it
		}
	}
	return out, nil
}
