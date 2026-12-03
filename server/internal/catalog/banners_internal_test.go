package catalog

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type mapCache map[string][]byte

func (c mapCache) Get(_ context.Context, key string, dst any) (bool, error) {
	b, ok := c[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, dst)
}

func (c mapCache) Set(_ context.Context, key string, v any, _ time.Duration) error {
	b, err := json.Marshal(v)
	c[key] = b
	return err
}

func TestSharpestBackdropSwapsInTheMeasuredBanner(t *testing.T) {
	ctx := context.Background()
	cands := []any{"https://art/a.jpg", "https://art/b.jpg"}
	cache := mapCache{}
	cache.Set(ctx, bannerKey([]string{"https://art/a.jpg", "https://art/b.jpg"}), "https://art/b.jpg", time.Hour)
	r := &Registry{Banners: NewBanners(cache)}

	meta := Metadata{"backdrop": "https://art/a.jpg", "backdrop_candidates": cands}
	got := r.sharpestBackdrop(ctx, meta)
	if got["backdrop"] != "https://art/b.jpg" {
		t.Errorf("backdrop = %v", got["backdrop"])
	}
	if _, ok := got["backdrop_candidates"]; ok {
		t.Error("candidates left in the metadata")
	}
	if meta["backdrop"] != "https://art/a.jpg" {
		t.Error("provider metadata changed in place")
	}

	// Without a picker the provider's banner stays.
	none := (&Registry{}).sharpestBackdrop(ctx, meta)
	if none["backdrop"] != "https://art/a.jpg" {
		t.Errorf("no picker: %v", none["backdrop"])
	}
}
