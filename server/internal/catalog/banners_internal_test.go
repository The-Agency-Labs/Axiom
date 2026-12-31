package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/providers/anilist"
)

type mapCache map[string][]byte

func (c mapCache) Get(_ context.Context, key string, dst any) (bool, error) {
	b, ok := c[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, dst)
}

func (c mapCache) Set(_ context.Context, key string, v any, _ time.Duration) error {
	b, err := json.Marshal(v)
	c[key] = b
	return err
}

func TestSharpestBackdropSwapsInTheMeasuredBanner(t *testing.T) {
	ctx := context.Background()
	cands := []any{"https://art/a.jpg", "https://art/b.jpg"}
	cache := mapCache{}
	cache.Set(ctx, bannerKey([]string{"https://art/a.jpg", "https://art/b.jpg"}), "https://art/b.jpg", time.Hour)
	r := &Registry{Banners: NewBanners(cache)}

	meta := Metadata{"backdrop": "https://art/a.jpg", "backdrop_candidates": cands}
	got := r.sharpestBackdrop(ctx, meta)
	if got["backdrop"] != "https://art/b.jpg" {
		t.Errorf("backdrop = %v", got["backdrop"])
	}
	if _, ok := got["backdrop_candidates"]; ok {
		t.Error("candidates left in the metadata")
	}
	if meta["backdrop"] != "https://art/a.jpg" {
		t.Error("provider metadata changed in place")
	}

	// Without a picker the provider's banner stays.
	none := (&Registry{}).sharpestBackdrop(ctx, meta)
	if none["backdrop"] != "https://art/a.jpg" {
		t.Errorf("no picker: %v", none["backdrop"])
	}
}

func TestMangaBannerOnlyWhenGoodEnough(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		q    bannerQuality
		want bool
	}{
		{"sharp and wide", bannerQuality{Width: 1900, Detail: 4.5}, true},
		{"enlarged", bannerQuality{Width: 1900, Detail: 0.7}, false},
		{"too small", bannerQuality{Width: 1255, Detail: 3.9}, false},
	} {
		url := "https://anilist/" + tc.name + ".jpg"
		cache := mapCache{}
		cache.Set(ctx, bannerQualityPrefix+bannerKey([]string{url}), tc.q, time.Hour)
		r := &Registry{Banners: NewBanners(cache)}
		r.P.AniList = fixedGraphQL(`{"Media":{"bannerImage":"` + url + `"}}`)
		meta := r.withMangaBanner(ctx, SourceMAL, "13", Metadata{"title": "x"})
		if got := meta["backdrop"] == url; got != tc.want {
			t.Errorf("%s: backdrop = %v", tc.name, meta["backdrop"])
		}
	}
}

// fixedGraphQL is an AniList client that answers every GraphQL query with one body.
type fixedGraphQL string

func (f fixedGraphQL) GraphQL(context.Context, string, map[string]any) (json.RawMessage, error) {
	return json.RawMessage(f), nil
}
func (fixedGraphQL) Anime(context.Context, string) (Metadata, error) { return nil, nil }
func (fixedGraphQL) Manga(context.Context, string) (Metadata, error) { return nil, nil }
func (fixedGraphQL) Search(context.Context, string, string, int, bool) (SearchPage, error) {
	return nil, nil
}
func (fixedGraphQL) SearchFormats(context.Context, string, string, int, bool, anilist.Formats) (SearchPage, error) {
	return nil, nil
}
func (fixedGraphQL) EpisodeMedia(context.Context, string, string) anilist.EpisodeMedia {
	return anilist.EpisodeMedia{}
}
func (fixedGraphQL) Credits(context.Context, string, string) ([]anilist.VoiceCredit, error) {
	return nil, nil
}

func TestMeasureReadsPNGAndRefusesHugeArt(t *testing.T) {
	files := map[string][]byte{}
	for name, r := range map[string]image.Rectangle{"/ok.png": image.Rect(0, 0, 1900, 400), "/huge.png": image.Rect(0, 0, 5000, 2000)} {
		var b bytes.Buffer
		if err := png.Encode(&b, image.NewGray(r)); err != nil {
			t.Fatal(err)
		}
		files[name] = b.Bytes()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(files[r.URL.Path]) }))
	defer srv.Close()
	b := NewBanners(mapCache{})
	if _, w, err := b.measure(context.Background(), srv.URL+"/ok.png"); err != nil || w != 1900 {
		t.Errorf("PNG banner: width %d, %v", w, err)
	}
	if _, _, err := b.measure(context.Background(), srv.URL+"/huge.png"); err == nil {
		t.Error("huge art was decoded")
	}
}

func TestAsSeriesNamesALaterSeasonAfterTheShow(t *testing.T) {
	show := Metadata{"title": "Attack on Titan", "release_year": 2013}
	got := asSeries(Metadata{"title": "Attack on Titan Season 2", "native_title": "Shingeki no Kyojin Season 2", "release_year": 2017}, show)
	if got["title"] != "Attack on Titan" || got["release_year"] != 2013 || got["native_title"] != nil {
		t.Errorf("season 2 hit = %v", got)
	}
	got = asSeries(Metadata{"title": "Attack on Titan", "native_title": "Shingeki no Kyojin"}, show)
	if got["native_title"] != "Shingeki no Kyojin" {
		t.Errorf("first season hit = %v", got)
	}
}

func (f fixedGraphQL) GraphQLPages(ctx context.Context, q string, v map[string]any, _ int) (json.RawMessage, error) {
	return f.GraphQL(ctx, q, v)
}
