package library

import (
	"fmt"
	"testing"
	"time"
)

// Marking a long season is more plays than a page holds; none may be skipped.
func TestActivityPagesShowEveryPlayOnce(t *testing.T) {
	f := newFixture(t)
	other := f.show("99", "Other", season(1, "2020-01-01", 1, 10))
	long := f.show("100", "Long", season(1, "2020-01-01", 1, 60))
	for i := 1; i <= 8; i++ {
		f.env.Advance(24 * time.Hour)
		f.watch(other, 1, i, SourceManual)
	}
	f.env.Advance(24 * time.Hour)
	if err := f.svc.SetSeasonStatus(ctx, f.user, long.ID, 1, Completed, SourceManual, f.env.Now()); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	var cur *ActivityCursor
	for pages := 0; ; pages++ {
		if pages > 100 {
			t.Fatal("the feed never ends")
		}
		p, err := f.svc.Activity(ctx, f.user, ActivityQuery{Limit: 20, Cursor: cur})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range p.Entries {
			if r.Kind != "watch" {
				continue
			}
			first := *r.Episode
			if r.FirstEpisode != nil {
				first = *r.FirstEpisode
			}
			for e := first; e <= *r.Episode; e++ {
				seen[fmt.Sprint(r.Item.Title, e)]++
			}
		}
		if cur = p.Next; cur == nil {
			break
		}
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("%s listed %d times", k, n)
		}
	}
	if len(seen) != 68 {
		t.Errorf("%d of 68 plays listed", len(seen))
	}
}
