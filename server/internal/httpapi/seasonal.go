package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/auth"
	"github.com/the-agency-labs/axiom/server/internal/catalog"
	"github.com/the-agency-labs/axiom/server/internal/jobs"
)

// Seasonal anime: what aired (or is announced to air) in a Winter/Spring/
// Summer/Fall of a year, read from AniList, which files every anime under a
// season. Titles open through their MyAnimeList id when they have one.

var seasonNames = []string{"WINTER", "SPRING", "SUMMER", "FALL"}

const (
	seasonalYearsBack    = 3
	seasonalYearsForward = 3
	// seasonalMaxYearsAhead stops a stray far-future placeholder from stretching the list.
	seasonalMaxYearsAhead = 10
	seasonalPages         = 4 // 4 x 50 titles per season
	seasonalPerPage       = 50
	seasonalTTL           = 6 * time.Hour      // older answers are read again
	seasonalKeep          = 7 * 24 * time.Hour // and shown meanwhile
)

// seasonOf is the season (index into seasonNames) of a month.
func seasonOfMonth(m time.Month) int { return (int(m) - 1) / 3 }

type seasonRef struct {
	Season string `json:"season"` // "winter" ... "fall"
	Year   int    `json:"year"`
	Label  string `json:"label"` // "Winter 2027"
}

func newSeasonRef(index, year int) seasonRef {
	name := strings.ToLower(seasonNames[index])
	return seasonRef{Season: name, Year: year, Label: strings.ToUpper(name[:1]) + name[1:] + " " + strconv.Itoa(year)}
}

// seasonsBetween lists the seasons from (y0, s0) to (y1, s1) inclusive, oldest first.
func seasonsBetween(y0, s0, y1, s1 int) []seasonRef {
	var out []seasonRef
	for y, s := y0, s0; y < y1 || (y == y1 && s <= s1); {
		out = append(out, newSeasonRef(s, y))
		if s++; s == 4 {
			s, y = 0, y+1
		}
	}
	return out
}

// seasonWindow is the seasons offered: seasonalYearsBack years before the
// current season to seasonalYearsForward after it, extended to lastAnnounced
// (year, season index; zero year = none) when anime is announced further out.
func seasonWindow(now time.Time, lastAnnouncedYear, lastAnnouncedSeason int) []seasonRef {
	y, s := now.Year(), seasonOfMonth(now.Month())
	endY, endS := y+seasonalYearsForward, s
	if lastAnnouncedYear > endY || (lastAnnouncedYear == endY && lastAnnouncedSeason > endS) {
		endY, endS = lastAnnouncedYear, lastAnnouncedSeason
	}
	if maxY := y + seasonalMaxYearsAhead; endY > maxY {
		endY = maxY
	}
	return seasonsBetween(y-seasonalYearsBack, s, endY, endS)
}

// seasonalQuery asks for pages from..to (p1, p2, ...) in one round trip.
func seasonalQuery(from, to int) string {
	var b strings.Builder
	b.WriteString("query ($season: MediaSeason, $year: Int) {\n")
	for p := from; p <= to; p++ {
		fmt.Fprintf(&b, "  p%d: Page(page: %d, perPage: %d) { ...Titles }\n", p, p, seasonalPerPage)
	}
	b.WriteString(`}
fragment Titles on Page {
  media(type: ANIME, season: $season, seasonYear: $year, isAdult: false, sort: [POPULARITY_DESC, ID]) {
    id idMal format episodes averageScore
    title { userPreferred english romaji }
    coverImage { large }
    startDate { year month day }
    studios(isMain: true) { nodes { name } }
  }
}`)
	return b.String()
}

const announcedQuery = `
query {
  Page(page: 1, perPage: 50) {
    media(type: ANIME, status: NOT_YET_RELEASED, isAdult: false, sort: [START_DATE_DESC]) {
      season seasonYear startDate { year month }
    }
  }
}`

type seasonalGraphQL interface {
	GraphQL(ctx context.Context, query string, variables map[string]any) (json.RawMessage, error)
	GraphQLPages(ctx context.Context, query string, variables map[string]any, pages int) (json.RawMessage, error)
}

// lastAnnounced finds the furthest season with an announced, unreleased anime.
func lastAnnounced(ctx context.Context, g seasonalGraphQL) (year, season int, err error) {
	raw, err := g.GraphQL(ctx, announcedQuery, nil)
	if err != nil {
		return 0, 0, err
	}
	var resp struct {
		Page struct {
			Media []struct {
				Season     *string `json:"season"`
				SeasonYear *int    `json:"seasonYear"`
				StartDate  struct {
					Year  *int `json:"year"`
					Month *int `json:"month"`
				} `json:"startDate"`
			} `json:"media"`
		} `json:"Page"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return 0, 0, err
	}
	for _, m := range resp.Page.Media {
		y, s := 0, 0
		switch {
		case m.SeasonYear != nil && m.Season != nil:
			y = *m.SeasonYear
			for i, n := range seasonNames {
				if n == *m.Season {
					s = i
				}
			}
		case m.StartDate.Year != nil && m.StartDate.Month != nil && *m.StartDate.Month >= 1 && *m.StartDate.Month <= 12:
			y, s = *m.StartDate.Year, seasonOfMonth(time.Month(*m.StartDate.Month))
		}
		if y > year || (y == year && s > season) {
			year, season = y, s
		}
	}
	return year, season, nil
}

type seasonalTitle struct {
	MediaType string  `json:"media_type"`
	Source    string  `json:"source"`
	MediaID   string  `json:"media_id"`
	Title     string  `json:"title"`
	Image     string  `json:"image"`
	Format    string  `json:"format,omitempty"`
	Episodes  *int    `json:"episodes"`
	Score     *int    `json:"score"`
	Studio    string  `json:"studio,omitempty"`
	StartDate *string `json:"start_date"`
}

// seasonalTitles reads one season's anime, highest rated first.
func seasonalTitles(ctx context.Context, g seasonalGraphQL, season string, year int) ([]seasonalTitle, error) {
	type titlesPage struct {
		Media []struct {
			ID           int64  `json:"id"`
			IDMal        *int64 `json:"idMal"`
			Format       string `json:"format"`
			Episodes     *int   `json:"episodes"`
			AverageScore *int   `json:"averageScore"`
			Title        struct {
				UserPreferred string `json:"userPreferred"`
				English       string `json:"english"`
				Romaji        string `json:"romaji"`
			} `json:"title"`
			CoverImage struct {
				Large string `json:"large"`
			} `json:"coverImage"`
			StartDate struct {
				Year, Month, Day *int
			} `json:"startDate"`
			Studios struct {
				Nodes []struct {
					Name string `json:"name"`
				} `json:"nodes"`
			} `json:"studios"`
		} `json:"media"`
	}
	resp := map[string]titlesPage{}
	read := func(from, to int) error {
		raw, err := g.GraphQLPages(ctx, seasonalQuery(from, to), map[string]any{"season": strings.ToUpper(season), "year": year}, to-from+1)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, &resp)
	}
	// AniList counts every page asked for, so the last one, which few seasons
	// fill, is read only when the ones before it are full.
	if err := read(1, seasonalPages-1); err != nil {
		return nil, err
	}
	if len(resp["p"+strconv.Itoa(seasonalPages-1)].Media) == seasonalPerPage {
		if err := read(seasonalPages, seasonalPages); err != nil {
			return nil, err
		}
	}
	out := []seasonalTitle{}
	seen := map[string]bool{}
	for page := 1; page <= seasonalPages; page++ {
		for _, m := range resp["p"+strconv.Itoa(page)].Media {
			t := seasonalTitle{
				MediaType: catalog.KindAnime, Source: catalog.SourceAniList, MediaID: strconv.FormatInt(m.ID, 10),
				Title: m.Title.UserPreferred, Image: m.CoverImage.Large, Episodes: m.Episodes, Format: m.Format,
			}
			if m.IDMal != nil && *m.IDMal != 0 {
				t.Source, t.MediaID = catalog.SourceMAL, strconv.FormatInt(*m.IDMal, 10)
			}
			if m.Format == "MOVIE" {
				t.MediaType = catalog.KindAnimeMovie
			}
			if m.Title.English != "" {
				t.Title = m.Title.English
			}
			if t.Title == "" {
				t.Title = m.Title.Romaji
			}
			if m.AverageScore != nil && *m.AverageScore > 0 {
				t.Score = m.AverageScore
			}
			if len(m.Studios.Nodes) > 0 {
				t.Studio = m.Studios.Nodes[0].Name
			}
			if d := m.StartDate; d.Year != nil && d.Month != nil && d.Day != nil {
				v := time.Date(*d.Year, time.Month(*d.Month), *d.Day, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
				t.StartDate = &v
			}
			// Two entries can share a MyAnimeList id; the more popular one stands for both.
			if id := t.Source + ":" + t.MediaID; !seen[id] {
				seen[id] = true
				out = append(out, t)
			}
		}
	}
	sortByScore(out)
	return out, nil
}

// sortByScore puts the highest rated first and titles without a score last;
// equal scores keep their order (most popular first).
func sortByScore(titles []seasonalTitle) {
	score := func(t seasonalTitle) int {
		if t.Score == nil {
			return 0
		}
		return *t.Score
	}
	slices.SortStableFunc(titles, func(a, b seasonalTitle) int { return score(b) - score(a) })
}

// seasonalSaved is a cached AniList answer and when it was read.
type seasonalSaved[T any] struct {
	At   time.Time `json:"at"`
	Data T         `json:"data"`
}

// seasonalCached returns the saved answer for key at once, reading it again in
// the background when it is older than seasonalTTL. Only an answer never read
// before (or not for seasonalKeep) makes the caller wait.
func seasonalCached[T any](ctx context.Context, s *Server, key string, read func(ctx context.Context) (T, error)) (T, error) {
	var saved seasonalSaved[T]
	if ok, _ := s.Cache.Get(ctx, key, &saved); ok {
		if time.Since(saved.At) > seasonalTTL {
			if _, busy := s.seasonalBusy.LoadOrStore(key, true); !busy {
				go func() {
					defer s.seasonalBusy.Delete(key)
					bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
					defer cancel()
					if err := seasonalRead(bg, s, key, read); err != nil {
						slog.WarnContext(bg, "seasonal: refresh failed", "key", key, "err", err)
					}
				}()
			}
		}
		return saved.Data, nil
	}
	err := s.Cache.GetOrFetch(ctx, key, seasonalKeep, &saved, func() (any, error) {
		data, err := read(ctx)
		return seasonalSaved[T]{At: time.Now().UTC(), Data: data}, err
	})
	return saved.Data, err
}

// seasonalRead reads key from AniList and saves it.
func seasonalRead[T any](ctx context.Context, s *Server, key string, read func(ctx context.Context) (T, error)) error {
	data, err := read(ctx)
	if err != nil {
		return err
	}
	return s.Cache.Set(ctx, key, seasonalSaved[T]{At: time.Now().UTC(), Data: data}, seasonalKeep)
}

const announcedKey = "seasonal:v2:last-announced"

func seasonalKey(season string, year int) string {
	return "seasonal:v2:" + season + ":" + strconv.Itoa(year)
}

func readAnnounced(g seasonalGraphQL) func(context.Context) ([2]int, error) {
	return func(ctx context.Context) ([2]int, error) {
		y, sn, err := lastAnnounced(ctx, g)
		return [2]int{y, sn}, err
	}
}

func readSeason(g seasonalGraphQL, season string, year int) func(context.Context) ([]seasonalTitle, error) {
	return func(ctx context.Context) ([]seasonalTitle, error) { return seasonalTitles(ctx, g, season, year) }
}

// RegisterJobs keeps the seasons people open most (last, this and next) ready,
// so they never wait for AniList. Call before the job manager runs.
func (s *Server) RegisterJobs(m *jobs.Manager) {
	g := s.Catalog.Reg.P.AniList
	if g == nil {
		return
	}
	m.Every("seasonal-warm", seasonalTTL, func(ctx context.Context) error {
		errs := []error{seasonalRead(ctx, s, announcedKey, readAnnounced(g))}
		now := s.Library.Now()
		this := now.Year()*4 + seasonOfMonth(now.Month())
		for _, at := range []int{this, this + 1, this - 1} {
			ref := newSeasonRef(at%4, at/4)
			errs = append(errs, seasonalRead(ctx, s, seasonalKey(ref.Season, ref.Year), readSeason(g, ref.Season, ref.Year)))
		}
		return errors.Join(errs...)
	})
}

func (s *Server) seasonalRoutes(mux *http.ServeMux) {
	// GET /seasonal/seasons: the seasons to browse, oldest first, and the current one.
	mux.Handle("GET /api/v1/seasonal/seasons", auth.Require(JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		g := s.Catalog.Reg.P.AniList
		if g == nil {
			return nil, Errorf(http.StatusServiceUnavailable, "AniList is not available")
		}
		// The default window still works without the extension.
		last, _ := seasonalCached(r.Context(), s, announcedKey, readAnnounced(g))
		now := s.Library.Now()
		return map[string]any{
			"current": newSeasonRef(seasonOfMonth(now.Month()), now.Year()),
			"seasons": seasonWindow(now, last[0], last[1]),
		}, nil
	})))

	// GET /seasonal?season=winter&year=2027: the anime of one season.
	mux.Handle("GET /api/v1/seasonal", auth.Require(JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		g := s.Catalog.Reg.P.AniList
		if g == nil {
			return nil, Errorf(http.StatusServiceUnavailable, "AniList is not available")
		}
		season := strings.ToLower(r.URL.Query().Get("season"))
		year, err := strconv.Atoi(r.URL.Query().Get("year"))
		valid := false
		for _, n := range seasonNames {
			valid = valid || strings.ToLower(n) == season
		}
		now := s.Library.Now()
		if !valid || err != nil || year < now.Year()-seasonalYearsBack-1 || year > now.Year()+seasonalMaxYearsAhead {
			return nil, Errorf(http.StatusUnprocessableEntity, "season must be winter, spring, summer or fall, and year a nearby year")
		}
		titles, err := seasonalCached(r.Context(), s, seasonalKey(season, year), readSeason(g, season, year))
		if err != nil {
			return nil, Errorf(http.StatusBadGateway, "AniList could not be reached")
		}
		return map[string]any{"season": newSeasonRef(indexOfSeason(season), year), "results": titles}, nil
	})))
}

func indexOfSeason(name string) int {
	for i, n := range seasonNames {
		if strings.ToLower(n) == name {
			return i
		}
	}
	return 0
}
