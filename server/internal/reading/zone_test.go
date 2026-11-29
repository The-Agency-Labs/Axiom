package reading_test

import (
	"testing"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/reading"
	"github.com/the-agency-labs/axiom/server/internal/reading/readingtest"
)

// zoned is two page turns at `at`, reported by a device `offset` hours from UTC.
func zoned(t *testing.T, env *readingtest.Env, page int64, at time.Time, offset int) {
	t.Helper()
	a, b := stat(page, at, 60), stat(page+1, at.Add(time.Minute), 60)
	a.UTCOffset, b.UTCOffset = ptr(int64(offset*60)), ptr(int64(offset*60))
	if _, err := env.Reading.IngestKOReader(ctx, env.User, reading.KOBook{MD5: "trip", PageStats: []reading.PageStat{a, b}}, ""); err != nil {
		t.Fatal(err)
	}
}

// A reading day is the date on the device, so a trip keeps the streak even
// though the same sessions would skip a day dated at home.
func TestStreakFollowsTheDeviceClockAbroad(t *testing.T) {
	env := readingtest.NewEnv(t, t0) // 2026-11-25 12:00 UTC
	if _, err := env.Conn.Exec(`UPDATE users SET timezone = 'America/Toronto' WHERE id = ?`, env.User); err != nil {
		t.Fatal(err)
	}
	// At home, the evening of the 23rd (the 24th in UTC).
	zoned(t, env, 1, time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC), -5)
	// In Tokyo: late on the 24th, then early on the 25th, both the 24th at home.
	zoned(t, env, 10, time.Date(2026, 11, 24, 14, 0, 0, 0, time.UTC), 9)
	zoned(t, env, 20, time.Date(2026, 11, 24, 16, 0, 0, 0, time.UTC), 9)

	today, err := env.Reading.Today(ctx, env.User)
	if err != nil || today.Format("2006-01-02") != "2026-11-25" {
		t.Fatalf("today on the device = %v %v", today, err)
	}
	current, longest, err := env.Reading.Streaks(ctx, env.User)
	if err != nil || current != 3 || longest != 3 {
		t.Fatalf("streak = %d/%d %v", current, longest, err)
	}
	days, err := env.Reading.Journal(ctx, env.User, today.AddDate(0, 0, -2), today)
	if err != nil || len(days) != 3 || days[0].Date != "2026-11-25" || days[2].Date != "2026-11-23" {
		t.Fatalf("journal = %+v %v", days, err)
	}
	// A one-day range holds only what was read on that day, wherever it was.
	rows, err := env.Reading.ListSessions(ctx, env.User, today, today, 10)
	if err != nil || len(rows) != 1 || rows[0].Session.StartPage.Int64 != 20 {
		t.Fatalf("sessions today = %+v %v", rows, err)
	}
}

// Flying west, the latest day read can be later than today: the streak holds.
func TestStreakHoldsWhenTodayFallsBehind(t *testing.T) {
	env := readingtest.NewEnv(t, t0)
	zoned(t, env, 1, t0.AddDate(0, 0, -1), 0)
	zoned(t, env, 10, t0.Add(-time.Hour), 14) // already the 26th there
	zoned(t, env, 20, t0.Add(-30*time.Minute), -11)
	if current, _, err := env.Reading.Streaks(ctx, env.User); err != nil || current != 3 {
		t.Fatalf("streak = %d %v", current, err)
	}
}

// Without an offset from the device, the user's time zone dates the reading.
func TestReadingWithoutOffsetUsesTheUsersZone(t *testing.T) {
	env := readingtest.NewEnv(t, t0)
	if _, err := env.Conn.Exec(`UPDATE users SET timezone = 'America/Toronto' WHERE id = ?`, env.User); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC) // 21:00 on the 24th at home
	if _, err := env.Reading.IngestKOReader(ctx, env.User, reading.KOBook{MD5: "home", PageStats: []reading.PageStat{stat(1, at, 60)}}, ""); err != nil {
		t.Fatal(err)
	}
	days, err := env.Reading.Journal(ctx, env.User, at.AddDate(0, 0, -2), at)
	if err != nil || len(days) != 1 || days[0].Date != "2026-11-24" {
		t.Fatalf("journal = %+v %v", days, err)
	}
	// An offset no zone has is ignored.
	bad := stat(5, at.Add(time.Hour), 60)
	bad.UTCOffset = ptr(int64(99 * 60))
	if _, err := env.Reading.IngestKOReader(ctx, env.User, reading.KOBook{MD5: "home", PageStats: []reading.PageStat{bad}}, ""); err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := env.Conn.QueryRow(`SELECT count(*) FROM page_events WHERE utc_offset IS NOT NULL`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("stored offsets = %d %v", stored, err)
	}
}
