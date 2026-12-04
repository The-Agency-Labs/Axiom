package catalog

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"

	"github.com/the-agency-labs/axiom/server/internal/providers"
)

// Manga have no banner art on MAL or MangaUpdates; AniList has a wide one
// (1900x400) for most manga and manhwa, found by its own id or the MAL id.

const anilistMangaBannerQuery = `
query ($id: Int, $idMal: Int) {
  Media(id: $id, idMal: $idMal, type: MANGA) { bannerImage }
}`

// withMangaBanner adds AniList's banner to a MAL or AniList manga as its
// backdrop, when it is sharp enough (see Banners.Good). Answers are remembered for the process (a manga without one
// included); when AniList can't be asked the manga goes without until the
// next read.
func (r *Registry) withMangaBanner(ctx context.Context, source, id string, meta Metadata) Metadata {
	if r.P.AniList == nil || meta == nil {
		return meta
	}
	if b, ok := meta["backdrop"].(string); ok && b != "" {
		return meta
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return meta
	}
	vars := map[string]any{}
	switch source {
	case SourceMAL:
		vars["idMal"] = n
	case SourceAniList:
		vars["id"] = n
	default:
		return meta
	}
	key := source + ":" + id
	banner, known := r.mangaBanners.Load(key)
	if !known {
		raw, err := r.P.AniList.GraphQL(ctx, anilistMangaBannerQuery, vars)
		if err != nil {
			if !providers.NotFound(err) {
				slog.WarnContext(ctx, "catalog: manga banner unavailable", "source", source, "id", id, "err", err)
				return meta
			}
			raw = nil
		}
		var resp struct {
			Media *struct {
				BannerImage *string `json:"bannerImage"`
			} `json:"Media"`
		}
		s := ""
		if raw != nil && json.Unmarshal(raw, &resp) == nil && resp.Media != nil && resp.Media.BannerImage != nil {
			s = *resp.Media.BannerImage
		}
		r.mangaBanners.Store(key, s)
		banner = s
	}
	// AniList has one banner per manga, often small or enlarged art: shown
	// only once measured good enough, else the page keeps the blurred cover.
	if banner == "" || !r.Banners.Good(ctx, banner.(string)) {
		return meta
	}
	out := copyMap(meta)
	out["backdrop"] = banner
	return out
}
