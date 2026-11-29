package catalog_test

import (
	"context"
	"testing"

	"github.com/the-agency-labs/axiom/server/internal/catalog"
	"github.com/the-agency-labs/axiom/server/internal/providers"
)

// japaneseTVDB serves one series whose original title is in Japanese script.
type japaneseTVDB struct {
	catalog.TVDB
	lang, native string
}

func (j japaneseTVDB) Series(_ context.Context, id string) (catalog.Metadata, error) {
	return catalog.Metadata{"media_id": id, "title": "Attack on Titan", "native_title": j.native, "original_language": j.lang}, nil
}

func TestJapaneseShowsKeepTheRomanizedTitle(t *testing.T) {
	env := tvdbEnv(t)
	env.Mappings.AddTVDBShow(8000, 1, 0, 11, 111)
	al := &fakeAniList{graphql: `{"Media":{"title":{"romaji":"Shingeki no Kyojin"}}}`}
	for _, tc := range []struct {
		what, id, lang, native, want string
	}{
		{"mapped", "8000", "jpn", "進撃の巨人", "Shingeki no Kyojin"},
		{"unknown to AniList", "9999", "jpn", "ドラマ", ""},
		{"already latin", "8000", "jpn", "Shingeki", "Shingeki"},
		{"not Japanese", "8000", "zho", "进击", "进击"},
	} {
		reg := catalog.NewRegistry(catalog.Providers{TVDB: japaneseTVDB{lang: tc.lang, native: tc.native}, AniList: al}, env.Mappings)
		for _, kind := range []string{"anime", "tv"} {
			meta, err := reg.Metadata(ctx, kind, "tvdb", tc.id)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, tc.what+" ("+kind+")", providers.Str(meta, "native_title"), tc.want)
			if _, added := meta["anilist_id"]; added && kind == "tv" {
				t.Errorf("%s: a tv show gained mapping ids", tc.what)
			}
		}
	}
}
