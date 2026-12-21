package catalog

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"
)

// BackfillBackdrops re-reads, once, the tracked films, shows and games stored
// before banner art was kept with the item. It returns how many it refreshed;
// one item failing does not stop the run.
func (c *Catalog) BackfillBackdrops(ctx context.Context) (int, error) {
	items, err := c.Q.ListTrackedItems(ctx)
	if err != nil {
		return 0, err
	}
	done := 0
	for _, item := range items {
		if ctx.Err() != nil {
			return done, ctx.Err()
		}
		if item.Source != SourceTMDB && item.Source != SourceTVDB && item.Source != SourceIGDB {
			continue
		}
		var meta map[string]any
		if json.Unmarshal([]byte(item.Meta), &meta) != nil {
			continue
		}
		if _, has := meta["backdrop"]; has {
			continue
		}
		if _, err := c.RefreshItem(ctx, item); err != nil {
			slog.WarnContext(ctx, "catalog: banner art", "item", item.ID, "title", item.Title, "err", err)
			continue
		}
		done++
	}
	return done, nil
}

// bannerQueueRoom is how many measurements may wait before WarmBanners pauses,
// leaving room in the queue for the titles someone is opening.
const bannerQueueRoom = 16

// WarmBanners has the banner of every tracked show and manga measured ahead of
// time, so a title page shows its final banner on the first visit. What is
// already measured costs only the (cached) metadata read. It returns how many
// titles it went through; one failing does not stop the run.
func (c *Catalog) WarmBanners(ctx context.Context) (int, error) {
	if c.Reg.Banners == nil {
		return 0, nil
	}
	items, err := c.Q.ListTrackedItems(ctx)
	if err != nil {
		return 0, err
	}
	done := 0
	for _, item := range items {
		if !(IsShow(item.Kind) && item.Source == SourceTVDB) && item.Kind != KindManga {
			continue
		}
		for c.Reg.Banners.waiting() >= bannerQueueRoom {
			select {
			case <-ctx.Done():
				return done, ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if ctx.Err() != nil {
			return done, ctx.Err()
		}
		if _, err := c.Reg.Metadata(ctx, item.Kind, item.Source, item.ExternalID); err != nil {
			slog.WarnContext(ctx, "catalog: warm banner", "item", item.ID, "title", item.Title, "err", err)
			continue
		}
		done++
	}
	return done, nil
}
