package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/the-agency-labs/axiom/server/internal/catalog"
	"github.com/the-agency-labs/axiom/server/internal/providers"
)

// searchKindFamily lists the kinds that share a source's id space with kind:
// a TVDB series is tv or anime, a TMDB film a movie or an anime movie, so a
// title tracked as one is found when searched as the other.
func searchKindFamily(kind string) []string {
	switch kind {
	case catalog.KindTV, catalog.KindAnime:
		return []string{catalog.KindTV, catalog.KindAnime}
	case catalog.KindMovie, catalog.KindAnimeMovie:
		return []string{catalog.KindMovie, catalog.KindAnimeMovie}
	}
	return []string{kind}
}

// markInLibrary adds "library" to every search result the user already
// tracks: the current entry's id and status, and the kind it is tracked as.
func (s *Server) markInLibrary(ctx context.Context, userID int64, res providers.SearchPage) error {
	for _, r := range providers.List(res, "results") {
		kind := providers.Str(r, "media_type")
		source := providers.Str(r, "source")
		id := fmt.Sprint(r["media_id"])
		if kind == "" || source == "" || id == "" {
			continue
		}
		fam := searchKindFamily(kind)
		k2 := fam[len(fam)-1]
		var (
			entryID       int64
			status, track string
		)
		err := s.DB.QueryRowContext(ctx, `
			SELECT e.id, e.status, i.kind FROM entries e JOIN items i ON i.id = e.item_id
			WHERE e.user_id = ? AND i.source = ? AND i.external_id = ? AND i.kind IN (?, ?)
			ORDER BY i.kind = ? DESC, e.run DESC LIMIT 1`,
			userID, source, id, fam[0], k2, kind).Scan(&entryID, &status, &track)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		r["library"] = map[string]any{"entry_id": entryID, "status": status, "media_type": track}
	}
	return nil
}
