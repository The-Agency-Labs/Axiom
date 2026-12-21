package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/catalog"
	"github.com/the-agency-labs/axiom/server/internal/catalog/catalogtest"
)

// art draws 192x108 of random shapes; enlarged draws the same at a fifth of
// the size and scales it back up, like fan art enlarged from a small image.
func art(seed int64, enlarged bool) image.Image { return artSized(seed, enlarged, 192, 108) }

func artSized(seed int64, enlarged bool, w, h int) image.Image {
	rng := rand.New(rand.NewSource(seed))
	src := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			src.SetGray(x, y, color.Gray{uint8(rng.Intn(256))})
		}
	}
	if !enlarged {
		return src
	}
	small := image.NewGray(image.Rect(0, 0, w/5, h/5))
	for y := range h / 5 {
		for x := range w / 5 {
			small.SetGray(x, y, src.GrayAt(x*5, y*5))
		}
	}
	// Bilinear back up: smooth at pixel scale.
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			fx, fy := float64(x)/5, float64(y)/5
			x0, y0 := min(int(fx), w/5-2), min(int(fy), h/5-2)
			tx, ty := fx-float64(x0), fy-float64(y0)
			v := func(x, y int) float64 { return float64(small.GrayAt(x, y).Y) }
			top := v(x0, y0)*(1-tx) + v(x0+1, y0)*tx
			bot := v(x0, y0+1)*(1-tx) + v(x0+1, y0+1)*tx
			out.SetGray(x, y, color.Gray{uint8(top*(1-ty) + bot*ty)})
		}
	}
	return out
}

func TestDetailRanksRealArtAboveEnlarged(t *testing.T) {
	sharp, soft := catalog.Detail(art(1, false)), catalog.Detail(art(1, true))
	if sharp <= soft*2 {
		t.Fatalf("sharp %.2f, enlarged %.2f", sharp, soft)
	}
}

type memCache struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (c *memCache) Get(_ context.Context, key string, dst any) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.m[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, dst)
}

func (c *memCache) Set(_ context.Context, key string, v any, _ time.Duration) error {
	b, err := json.Marshal(v)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key] = b
	return err
}

func TestBannersPickTheSharpestInTheBackground(t *testing.T) {
	jpg := func(img image.Image) []byte {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	files := map[string][]byte{"/soft.jpg": jpg(art(2, true)), "/sharp.jpg": jpg(art(3, false))}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	cands := []string{srv.URL + "/soft.jpg", srv.URL + "/missing.jpg", srv.URL + "/sharp.jpg"}

	b := catalog.NewBanners(&memCache{m: map[string][]byte{}})
	if got := b.Pick(ctx, cands); got != "" {
		t.Fatalf("first pick = %q, want the default until measured", got)
	}
	deadline := time.Now().Add(10 * time.Second)
	for b.Pick(ctx, cands) == "" {
		if time.Now().After(deadline) {
			t.Fatal("never measured")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := b.Pick(ctx, cands); got != srv.URL+"/sharp.jpg" {
		t.Errorf("pick = %q", got)
	}
	// One candidate: nothing to choose, nothing downloaded.
	if got := b.Pick(ctx, cands[:1]); got != "" {
		t.Errorf("single candidate = %q", got)
	}
	// A nil Banners keeps the provider's pick.
	var none *catalog.Banners
	if got := none.Pick(ctx, cands); got != "" {
		t.Errorf("nil banners = %q", got)
	}
}

func TestBannersGoodNeedsWidthAndDetail(t *testing.T) {
	jpg := func(img image.Image) []byte {
		var b bytes.Buffer
		if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	// Soft: a smooth wash with no edges at pixel scale, like enlarged art.
	soft := image.NewGray(image.Rect(0, 0, 1600, 340))
	for y := range 340 {
		for x := range 1600 {
			soft.SetGray(x, y, color.Gray{uint8(x * 255 / 1600)})
		}
	}
	files := map[string][]byte{
		"/sharp.jpg": jpg(artSized(4, false, 1600, 340)),
		"/soft.jpg":  jpg(soft),
		"/small.jpg": jpg(artSized(6, false, 1200, 250)),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(files[r.URL.Path]) }))
	defer srv.Close()
	cache := &memCache{m: map[string][]byte{}}
	b := catalog.NewBanners(cache)
	want := map[string]bool{"/sharp.jpg": true, "/soft.jpg": false, "/small.jpg": false}
	for name := range want {
		if b.Good(ctx, srv.URL+name) {
			t.Fatalf("%s good before it was measured", name)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		cache.mu.Lock()
		n := len(cache.m)
		cache.mu.Unlock()
		if n == len(want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("measured %d of %d", n, len(want))
		}
		time.Sleep(20 * time.Millisecond)
	}
	for name, w := range want {
		if got := b.Good(ctx, srv.URL+name); got != w {
			t.Errorf("%s: good = %v, want %v", name, got, w)
		}
	}
}

func TestWarmBannersMeasuresTheTrackedManga(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, artSized(7, false, 1600, 340), nil); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(b.Bytes()) }))
	defer srv.Close()
	env := catalogtest.NewEnv(t, t0)
	env.Catalog.Reg = catalog.NewRegistry(catalog.Providers{
		AniList: &fakeAniList{graphql: `{"Media":{"bannerImage":"` + srv.URL + `/b.jpg"}}`}, MAL: malFake{named{"mal"}},
	}, nil)
	env.Catalog.Reg.Banners = catalog.NewBanners(&memCache{m: map[string][]byte{}})
	uid := env.User(t, "owner")
	item, err := env.Catalog.EnsureItem(ctx, "manga", "mal", "13")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Conn.Exec(`INSERT INTO entries (user_id, item_id, run, status, created_at, updated_at) VALUES (?, ?, 1, 'In progress', 'x', 'x')`, uid, item.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := env.Catalog.WarmBanners(ctx); err != nil || n != 1 {
		t.Fatalf("warmed %d, %v", n, err)
	}
	for deadline := time.Now().Add(10 * time.Second); !env.Catalog.Reg.Banners.Good(ctx, srv.URL+"/b.jpg"); {
		if time.Now().After(deadline) {
			t.Fatal("the banner was never measured")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
