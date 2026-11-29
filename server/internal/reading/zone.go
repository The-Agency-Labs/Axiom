package reading

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/db"
)

// A reading day is the date on the reader's own clock. The KOReader plugin
// reports its UTC offset with each page, so a day read abroad stays the day it
// was there. Reading without an offset (older history, other apps) is dated in
// the user's time zone.

const (
	dayLayout = "2006-01-02"
	// MinOffset and MaxOffset bound a UTC offset in minutes.
	MinOffset, MaxOffset = -12 * 60, 14 * 60
	// deviceZoneFor is how long after the last reading "today" still follows the device.
	deviceZoneFor = 48 * time.Hour
)

// Home is the user's time zone. UTC is the column's default, so it stands for
// "not set" and the server's zone is used.
func (s *Service) Home(ctx context.Context, userID int64) (*time.Location, error) {
	u, err := s.Q.GetUser(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return s.Loc, nil
	}
	if err != nil {
		return nil, err
	}
	if u.Timezone != "" && u.Timezone != "UTC" {
		if loc, err := time.LoadLocation(u.Timezone); err == nil {
			return loc, nil
		}
	}
	return s.Loc, nil
}

// dayOf is the date of a stored stamp: on the device's clock when it reported
// an offset, else in home.
func dayOf(stamp string, offset sql.NullInt64, home *time.Location) string {
	t := parseStamp(stamp)
	if offset.Valid {
		return t.UTC().Add(time.Duration(offset.Int64) * time.Minute).Format(dayLayout)
	}
	return t.In(home).Format(dayLayout)
}

// Year is the year of a session's reading day.
func Year(ss Session, home *time.Location) (int, bool) {
	t, err := time.Parse(dayLayout, dayOf(ss.StartedAt, ss.UtcOffset, home))
	return t.Year(), err == nil && t.Year() > 1
}

// date drops the clock from t, keeping its calendar date, as midnight UTC.
func date(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Today is the current date where the user is reading: by the offset of the
// device's latest recent session, else in the user's zone.
func (s *Service) Today(ctx context.Context, userID int64) (time.Time, error) {
	now := s.now()
	offset, err := s.Q.LatestReadingOffset(ctx, db.LatestReadingOffsetParams{UserID: userID, Since: Stamp(now.Add(-deviceZoneFor))})
	switch {
	case err == nil && offset.Valid:
		return date(now.Add(time.Duration(offset.Int64) * time.Minute)), nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return time.Time{}, err
	}
	home, err := s.Home(ctx, userID)
	if err != nil {
		return time.Time{}, err
	}
	return date(now.In(home)), nil
}

// bounds returns UTC stamps wide enough to hold every session dated start..end
// in any zone; callers then keep the sessions whose day is in the range.
func bounds(start, end time.Time) (string, string) {
	return Stamp(date(start).AddDate(0, 0, -2)), Stamp(date(end).AddDate(0, 0, 3))
}
