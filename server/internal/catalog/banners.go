package catalog

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // TVDB art and most AniList banners
	_ "image/png"  // some AniList banners
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// BannerCache is where the sharpest banner of a candidate set is remembered.
type BannerCache interface {
	Get(ctx context.Context, key string, dst any) (bool, error)
	Set(ctx context.Context, key string, value any, ttl time.Duration) error
}

const (
	bannerKeyPrefix = "banner_sharpest_v1_"
	bannerTTL       = 90 * 24 * time.Hour // art rarely changes; a new candidate set is a new key
	bannerRetryTTL  = 24 * time.Hour      // every download failed: keep the default, try again tomorrow
	bannerMaxBytes  = 12 << 20
	bannerMaxPixels = 9_000_000 // a little over 4K: larger art would not fit in the container's memory
)

// Banners picks the sharpest of a show's background candidates. Stated sizes
// say nothing of sharpness (much fan art is a small image enlarged to 1920x1080),
// so the art is downloaded and its fine detail measured. That happens in the
// background, one image at a time to keep memory low; until a set is measured
// the provider's own pick is shown.
type Banners struct {
	Cache  BannerCache
	Client *http.Client

	once    sync.Once
	queue   chan bannerJob
	mu      sync.Mutex
	pending map[string]bool
}

// NewBanners returns a Banners that remembers its picks in c.
func NewBanners(c BannerCache) *Banners {
	return &Banners{Cache: c, Client: &http.Client{Timeout: 30 * time.Second}}
}

func bannerKey(candidates []string) string {
	sum := sha1.Sum([]byte(strings.Join(candidates, "\n")))
	return bannerKeyPrefix + hex.EncodeToString(sum[:])
}

// Pick returns the sharpest candidate when this set has been measured. When it
// has not, it queues the measurement and returns "" (show the default).
func (b *Banners) Pick(ctx context.Context, candidates []string) string {
	if b == nil || len(candidates) < 2 {
		return ""
	}
	key := bannerKey(candidates)
	var best string
	if ok, err := b.Cache.Get(ctx, key, &best); err == nil && ok {
		return best
	}
	cands := append([]string(nil), candidates...)
	b.enqueue(key, func(ctx context.Context) {
		best, err := b.Sharpest(ctx, cands)
		ttl := bannerTTL
		if err != nil {
			slog.WarnContext(ctx, "catalog: banner sharpness", "err", err)
			best, ttl = "", bannerRetryTTL
		}
		if err := b.Cache.Set(ctx, key, best, ttl); err != nil {
			slog.WarnContext(ctx, "catalog: banner sharpness: cache", "err", err)
		}
	})
	return ""
}

// A banner is good enough to show alone (with no sharper one to choose) when
// it fills a desktop header without stretching and has real fine detail;
// enlarged art scores well under bannerMinDetail.
const (
	bannerMinWidth  = 1500
	bannerMinDetail = 2.0
)

type bannerQuality struct {
	Width  int     `json:"width"`
	Detail float64 `json:"detail"`
}

func (q bannerQuality) good() bool { return q.Width >= bannerMinWidth && q.Detail >= bannerMinDetail }

// Good reports whether a single banner is sharp enough to show. Until it has
// been measured (in the background) it is not.
func (b *Banners) Good(ctx context.Context, u string) bool {
	if b == nil || u == "" {
		return false
	}
	key := bannerQualityPrefix + bannerKey([]string{u})
	var q bannerQuality
	if ok, err := b.Cache.Get(ctx, key, &q); err == nil && ok {
		return q.good()
	}
	b.enqueue(key, func(ctx context.Context) {
		detail, width, err := b.measure(ctx, u)
		ttl := bannerTTL
		if err != nil {
			slog.WarnContext(ctx, "catalog: banner quality", "err", err)
			ttl = bannerRetryTTL
		}
		if err := b.Cache.Set(ctx, key, bannerQuality{Width: width, Detail: detail}, ttl); err != nil {
			slog.WarnContext(ctx, "catalog: banner quality: cache", "err", err)
		}
	})
	return false
}

const bannerQualityPrefix = "quality_v2_" // v2: PNG banners are read too

// waiting is how many measurements are queued or running.
func (b *Banners) waiting() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}

// enqueue runs job in the background worker unless the same key is already
// waiting. A full queue drops the job; it is asked again on a later visit.
func (b *Banners) enqueue(key string, job func(context.Context)) {
	b.once.Do(func() {
		b.queue = make(chan bannerJob, 256)
		b.pending = map[string]bool{}
		go b.work()
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending[key] {
		return
	}
	select {
	case b.queue <- bannerJob{key, job}:
		b.pending[key] = true
	default:
	}
}

type bannerJob struct {
	key string
	run func(context.Context)
}

func (b *Banners) work() {
	for j := range b.queue {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		j.run(ctx)
		cancel()
		b.mu.Lock()
		delete(b.pending, j.key)
		b.mu.Unlock()
	}
}

// Sharpest downloads each candidate and returns the one with the most fine
// detail. Candidates that fail to download or decode are skipped; it fails
// only when none could be measured.
func (b *Banners) Sharpest(ctx context.Context, candidates []string) (string, error) {
	best, bestScore := "", -1.0
	var firstErr error
	for _, u := range candidates {
		score, _, err := b.measure(ctx, u)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if score > bestScore {
			best, bestScore = u, score
		}
	}
	if best == "" {
		if firstErr == nil {
			firstErr = errors.New("no candidates")
		}
		return "", firstErr
	}
	return best, nil
}

// measure downloads an image and returns its fine detail and width.
func (b *Banners) measure(ctx context.Context, u string) (float64, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, 0, err
	}
	resp, err := b.Client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, bannerMaxBytes))
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", u, err)
	}
	// Look at the size before decoding: the pixels are what takes the memory.
	conf, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", u, err)
	}
	if conf.Width*conf.Height > bannerMaxPixels {
		return 0, 0, fmt.Errorf("%s: %dx%d is too large to measure", u, conf.Width, conf.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", u, err)
	}
	return Detail(img), img.Bounds().Dx(), nil
}

// Detail measures fine detail: the mean difference between each pixel's
// brightness and the average of its 2x2 block. A sharp image is full of edges
// at pixel scale; an enlarged one is smooth there, so it scores low whatever
// size it claims.
func Detail(img image.Image) float64 {
	r := img.Bounds()
	w, h := r.Dx()/2*2, r.Dy()/2*2
	if w == 0 || h == 0 {
		return 0
	}
	lum := func(x, y int) float64 {
		if yc, ok := img.(*image.YCbCr); ok {
			return float64(yc.Y[yc.YOffset(x, y)])
		}
		cr, cg, cb, _ := img.At(x, y).RGBA()
		return (0.299*float64(cr) + 0.587*float64(cg) + 0.114*float64(cb)) / 257
	}
	var sum float64
	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x += 2 {
			a, b := lum(r.Min.X+x, r.Min.Y+y), lum(r.Min.X+x+1, r.Min.Y+y)
			c, d := lum(r.Min.X+x, r.Min.Y+y+1), lum(r.Min.X+x+1, r.Min.Y+y+1)
			m := (a + b + c + d) / 4
			sum += abs(a-m) + abs(b-m) + abs(c-m) + abs(d-m)
		}
	}
	return sum / float64(w*h)
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
