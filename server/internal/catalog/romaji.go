package catalog

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"unicode"

	"github.com/the-agency-labs/axiom/server/internal/providers"
)

// The title kept under a Japanese show or film is its romanized name
// ("Shingeki no Kyojin"), never the Japanese script. AniList supplies it.

const anilistRomajiQuery = `
query ($id: Int) {
  Media(id: $id, type: ANIME) { title { romaji } }
}`

// japaneseScript reports whether s is written, at least partly, in kana or kanji.
func japaneseScript(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han)
	})
}

// subtitle is a romanized title to show under title: empty when it only repeats it.
func subtitle(romaji, title string) string {
	romaji = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(romaji), "(TV)"))
	if strings.EqualFold(romaji, strings.TrimSpace(title)) {
		return ""
	}
	return romaji
}

// romanizeSeries replaces the Japanese original title of a TVDB series with the
// romanized name of its first cour. A series AniList doesn't know gets no
// subtitle; when AniList can't be asked the original stays until the next read.
func (r *Registry) romanizeSeries(ctx context.Context, tvdbID string, meta Metadata) Metadata {
	if providers.Str(meta, "original_language") != "jpn" || !japaneseScript(providers.Str(meta, "native_title")) {
		return meta
	}
	out := copyMap(meta)
	var anilistID int64
	if v, ok := r.withTVDBMappingIDs(ctx, tvdbID, meta)["anilist_id"].(int64); ok {
		anilistID = v
	}
	if anilistID == 0 || r.P.AniList == nil {
		out["native_title"] = ""
		return out
	}
	romaji, err := r.romaji(ctx, anilistID)
	if err != nil {
		slog.WarnContext(ctx, "catalog: romanized title unavailable", "anilist_id", anilistID, "err", err)
		return meta
	}
	out["native_title"] = subtitle(romaji, providers.Str(meta, "title"))
	return out
}

// romaji is AniList's romanized title, asked once per process.
func (r *Registry) romaji(ctx context.Context, anilistID int64) (string, error) {
	if v, ok := r.romajiByID.Load(anilistID); ok {
		return v.(string), nil
	}
	raw, err := r.P.AniList.GraphQL(ctx, anilistRomajiQuery, map[string]any{"id": anilistID})
	if err != nil {
		return "", err
	}
	var resp struct {
		Media *struct {
			Title struct {
				Romaji string `json:"romaji"`
			} `json:"title"`
		} `json:"Media"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", err
	}
	name := ""
	if resp.Media != nil {
		name = resp.Media.Title.Romaji
	}
	r.romajiByID.Store(anilistID, name)
	return name, nil
}

// BackfillRomaji re-reads the tracked shows and anime films whose stored
// original title is still in Japanese script. It returns how many changed;
// one item failing does not stop the run.
func (c *Catalog) BackfillRomaji(ctx context.Context) (int, error) {
	items, err := c.Q.ListTrackedItems(ctx)
	if err != nil {
		return 0, err
	}
	done := 0
	for _, item := range items {
		if ctx.Err() != nil {
			return done, ctx.Err()
		}
		if !IsShow(item.Kind) && item.Kind != KindAnimeMovie {
			continue
		}
		if !japaneseScript(item.NativeTitle) {
			continue
		}
		updated, err := c.RefreshItem(ctx, item)
		if err != nil {
			slog.WarnContext(ctx, "catalog: romanized title", "item", item.ID, "title", item.Title, "err", err)
			continue
		}
		if updated.NativeTitle != item.NativeTitle {
			done++
		}
	}
	return done, nil
}
