package jellyfin

import (
	"testing"
	"time"
)

func TestSyncTriesAFailedPlayAgain(t *testing.T) {
	f := newFixture(t)
	f.env.TMDB.AddMovie("603", "The Matrix", "1999-03-31")
	day := func(n int) string {
		return f.env.Now().Add(time.Duration(n) * 24 * time.Hour).Format("2006-01-02T15:04:05.0000000Z")
	}
	j := &fakeJellyfin{played: []map[string]any{jfMovie("bad", "Later", "999", day(-2)), jfMovie("m1", "The Matrix", "603", day(-1))}}
	f.syncSetup(t, j)
	if _, err := f.svc.SyncUser(ctx, f.user, false); err != nil {
		t.Fatal(err)
	}
	f.env.TMDB.AddMovie("999", "Later", "2020-01-01") // the provider knows it now
	if _, err := f.svc.SyncUser(ctx, f.user, false); err != nil {
		t.Fatal(err)
	}
	if e := f.entry("tmdb", "999"); e.Run != 1 {
		t.Fatalf("the failed film was not imported: %+v", e)
	}
	if e := f.entry("tmdb", "603"); e.Run != 1 {
		t.Fatalf("reading the later film again made run %d", e.Run)
	}
}
