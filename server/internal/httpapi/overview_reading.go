package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/db"
)

// overviewDay is one day of reading (reading.services.daily_stats).
type overviewDay struct {
	Date     string `json:"date"`
	Pages    int    `json:"pages"`
	Chapters int    `json:"chapters"`
	Minutes  int    `json:"minutes"`
	Sessions int    `json:"sessions"`
}

// overviewDailyStats returns every day from first to last (inclusive) with
// the totals of the sessions dated on it, as the Reading page counts them.
func (s *Server) overviewDailyStats(ctx context.Context, userID int64, first, last time.Time) ([]overviewDay, error) {
	rows, err := s.readingService().DailyStats(ctx, userID, first, last)
	if err != nil {
		return nil, err
	}
	days := make([]overviewDay, len(rows))
	for i, d := range rows {
		days[i] = overviewDay{Date: d.Date, Pages: int(d.Pages), Chapters: int(d.Chapters), Minutes: int(d.Minutes), Sessions: int(d.Sessions)}
	}
	return days, nil
}

// overviewSessionDict is api.serializers.session_dict.
func (s *Server) overviewSessionDict(ctx context.Context, r db.ReadingSession) (map[string]any, error) {
	var item any
	if r.ItemID.Valid {
		it, err := s.Queries.GetItem(ctx, r.ItemID.Int64)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			item = overviewItem(it, "", nil, nil)
		}
	}
	nullInt := func(n sql.NullInt64) any {
		if !n.Valid {
			return nil
		}
		return n.Int64
	}
	return map[string]any{
		"id": r.ID, "source": r.Source, "title": r.Title, "item": item, "document_id": nullInt(r.DocumentID),
		"started_at": r.StartedAt, "ended_at": r.EndedAt, "minutes": overviewRound(float64(r.DurationSeconds) / 60),
		"pages_read": r.PagesRead, "chapters_read": r.ChaptersRead,
		"start_page": nullInt(r.StartPage), "end_page": nullInt(r.EndPage), "device": r.Device,
	}, nil
}
