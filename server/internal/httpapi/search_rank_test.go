package httpapi

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/catalog"
	"github.com/the-agency-labs/axiom/server/internal/catalog/catalogtest"
	"github.com/the-agency-labs/axiom/server/internal/providers"
)

func TestRankByTitle(t *testing.T) {
	var results []map[string]any
	for _, title := range []string{"Labyrinth of Peace", "Sousou no Frieren", "Frieren: Beyond Journey's End", "Frierenburg", "FRIEREN"} {
		results = append(results, map[string]any{"title": title})
	}
	rankByTitle(results, "frieren")
	var got []string
	for _, r := range results {
		got = append(got, r["title"].(string))
	}
	want := []string{"FRIEREN", "Frieren: Beyond Journey's End", "Sousou no Frieren", "Frierenburg", "Labyrinth of Peace"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRankByTitleReadsTheOriginalTitleToo(t *testing.T) {
	results := []map[string]any{
		{"title": "Onigiri"},
		{"title": "Demon Slayer: Kimetsu no Yaiba", "native_title": "Kimetsu no Yaiba"},
	}
	for _, q := range []string{"demon slayer", "kimetsu no yaiba"} {
		r := slices.Clone(results)
		rankByTitle(r, q)
		if r[0]["title"] == "Onigiri" {
			t.Errorf("%q: Onigiri first", q)
		}
	}
}

// downTMDB answers metadata like the fake TMDB, but its search is down.
type downTMDB struct{ *catalogtest.TMDB }

func (downTMDB) Search(context.Context, string, string, int, bool) (providers.SearchPage, error) {
	return nil, errors.New("down")
}

type upMAL struct{ catalog.MAL }

func (upMAL) Search(context.Context, string, string, int, bool) (providers.SearchPage, error) {
	return providers.SearchPage{"results": []providers.Metadata{{"media_id": 1, "source": "mal", "title": "Train"}}}, nil
}

func TestSearchAllNamesTheKindsThatFailed(t *testing.T) {
	s := &Server{Catalog: &catalog.Catalog{Reg: catalog.NewRegistry(catalog.Providers{TMDB: downTMDB{}, MAL: upMAL{}}, nil)}}
	// Movies are down, manga answers, books are not configured (not a failure).
	res, err := s.searchAll(context.Background(), []string{"movie", "manga", "book"}, "train", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := res["failed"].([]string); !slices.Equal(got, []string{"movie"}) {
		t.Errorf("failed = %v", got)
	}
	if n := len(providers.List(res, "results")); n != 1 {
		t.Errorf("%d results", n)
	}
}

type slowTMDB struct{ *catalogtest.TMDB }

func (slowTMDB) Search(ctx context.Context, _, _ string, _ int, _ bool) (providers.SearchPage, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestSearchAllDoesNotWaitForASlowProvider(t *testing.T) {
	defer func(d time.Duration) { searchAllWait = d }(searchAllWait)
	searchAllWait = 50 * time.Millisecond
	s := &Server{Catalog: &catalog.Catalog{Reg: catalog.NewRegistry(catalog.Providers{TMDB: slowTMDB{}, MAL: upMAL{}}, nil)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := s.searchAll(ctx, []string{"movie", "manga"}, "train", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := res["failed"].([]string); !slices.Equal(got, []string{"movie"}) || len(providers.List(res, "results")) != 1 {
		t.Errorf("failed = %v, results = %v", got, res["results"])
	}
}
