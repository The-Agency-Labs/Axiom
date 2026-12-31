// Package providers holds the shared HTTP client for metadata providers
// (TMDB, AniList, …): per-host rate limits, retries, caching, and the error
// type. Each provider lives in its own subpackage.
package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/the-agency-labs/axiom/server/internal/cache"
)

// Error is a provider failure. Its message matches the Django app's
// ProviderAPIError so clients see the same text.
type Error struct {
	Provider string // label, e.g. "The Movie Database"
	Status   int    // HTTP status, 0 for network errors
	Details  string
	Err      error
}

func (e *Error) Error() string {
	switch {
	case e.Status == 0 && e.Details != "":
		return fmt.Sprintf("There was an error contacting the %s API (network error): %s. Check the logs for more details.", e.Provider, e.Details)
	case e.Status == 0:
		return fmt.Sprintf("There was an error contacting the %s API (network error). Check the logs for more details.", e.Provider)
	case e.Details != "":
		return fmt.Sprintf("There was an error contacting the %s API (HTTP %d): %s. Check the logs for more details.", e.Provider, e.Status, e.Details)
	default:
		return fmt.Sprintf("There was an error contacting the %s API (HTTP %d). Check the logs for more details.", e.Provider, e.Status)
	}
}

func (e *Error) Unwrap() error { return e.Err }

// NotFound reports whether err is a provider 404.
func NotFound(err error) bool {
	var pe *Error
	return errors.As(err, &pe) && pe.Status == http.StatusNotFound
}

// NotFoundError builds the 404 error for a missing item ("Game with ID 12 not found").
func NotFoundError(provider, kind, id string) *Error {
	if kind == "" {
		kind = "item"
	}
	return &Error{Provider: provider, Status: http.StatusNotFound,
		Details: fmt.Sprintf("%s%s with ID %s not found", strings.ToUpper(kind[:1]), kind[1:], id)}
}

// Client is the shared HTTP client. Safe for concurrent use.
type Client struct {
	HTTP  *http.Client
	Cache *cache.Cache

	mu       sync.Mutex
	limiters map[string]*limiter
}

// NewClient returns a client with a 30 s timeout and the per-host limits
// the Django app used.
func NewClient(c *cache.Cache) *Client {
	return &Client{
		HTTP:  &http.Client{Timeout: 30 * time.Second},
		Cache: c,
		limiters: map[string]*limiter{
			"api4.thetvdb.com":       newLimiter(10, time.Second),
			"api.myanimelist.net":    newBurstLimiter(30, time.Minute, 6),
			"graphql.anilist.co":     newBurstLimiter(28, time.Minute, 12),
			"api.igdb.com":           newLimiter(3, time.Second),
			"comicvine.gamespot.com": newLimiter(190, time.Hour),
			"openlibrary.org":        newLimiter(20, time.Minute),
			"api.hardcover.app":      newBurstLimiter(50, time.Minute, 6),
			"boardgamegeek.com":      newLimiter(2, time.Second),
			"":                       newLimiter(5, time.Second), // everything else
		},
	}
}

// Request describes one provider call.
type Request struct {
	Provider string // label for errors
	Method   string // default GET
	URL      string
	Header   http.Header
	Body     any // JSON-encoded when set; a string or []byte is sent as-is
	Cost     int // how many requests the host counts this as (0 = 1)
}

// maxAttempts is the first try plus three retries.
const maxAttempts = 4

// Do performs the request, waiting for the host's rate limit, retrying
// network errors and 429/5xx up to 3 times (honouring Retry-After), and
// returns the body of a 2xx response.
func (c *Client) Do(ctx context.Context, req Request) ([]byte, error) {
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	var payload []byte
	rawBody := false
	switch b := req.Body.(type) {
	case nil:
	case string:
		payload, rawBody = []byte(b), true
	case []byte:
		payload, rawBody = b, true
	default:
		var err error
		if payload, err = json.Marshal(req.Body); err != nil {
			return nil, err
		}
	}
	var lastErr error
	// No pause after the last attempt: there is nothing left to wait for.
	pause := func(attempt int, retryAfter string) {
		if attempt < maxAttempts-1 {
			sleep(ctx, backoff(attempt, retryAfter))
		}
	}
	for attempt := 0; attempt < maxAttempts; attempt++ {
		httpReq, err := http.NewRequestWithContext(ctx, method, req.URL, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		for k, v := range req.Header {
			httpReq.Header[k] = v
		}
		if payload != nil && !rawBody && httpReq.Header.Get("Content-Type") == "" {
			httpReq.Header.Set("Content-Type", "application/json")
		}
		if httpReq.Header.Get("User-Agent") == "" {
			httpReq.Header.Set("User-Agent", "Axiom")
		}
		if err := c.limiterFor(httpReq.URL.Host).wait(ctx, req.Cost); err != nil {
			return nil, err
		}
		resp, err := c.HTTP.Do(httpReq)
		if err != nil {
			lastErr = &Error{Provider: req.Provider, Err: err}
			if ctx.Err() != nil {
				return nil, lastErr
			}
			pause(attempt, "")
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = &Error{Provider: req.Provider, Err: readErr}
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return body, nil
		}
		lastErr = &Error{Provider: req.Provider, Status: resp.StatusCode, Err: fmt.Errorf("%s", truncate(body))}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			slog.WarnContext(ctx, "provider retry", "provider", req.Provider, "status", resp.StatusCode, "attempt", attempt+1)
			pause(attempt, resp.Header.Get("Retry-After"))
			continue
		}
		slog.ErrorContext(ctx, "provider error", "provider", req.Provider, "status", resp.StatusCode, "body", truncate(body))
		return nil, lastErr
	}
	return nil, lastErr
}

// JSON performs the request and decodes a JSON response into dst.
func (c *Client) JSON(ctx context.Context, req Request, dst any) error {
	body, err := c.Do(ctx, req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return &Error{Provider: req.Provider, Status: http.StatusOK, Details: "invalid JSON response", Err: err}
	}
	return nil
}

// XML performs the request and decodes an XML response into dst.
func (c *Client) XML(ctx context.Context, req Request, dst any) error {
	body, err := c.Do(ctx, req)
	if err != nil {
		return err
	}
	if err := xml.Unmarshal(body, dst); err != nil {
		return &Error{Provider: req.Provider, Status: http.StatusOK, Details: "invalid XML response", Err: err}
	}
	return nil
}

// Cached returns the cached value for key, or runs fetch and caches its
// result for ttl. Concurrent calls for one key share a single fetch.
func (c *Client) Cached(ctx context.Context, key string, ttl time.Duration, dst any, fetch func() (any, error)) error {
	if c.Cache == nil {
		v, err := fetch()
		if err != nil {
			return err
		}
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, dst)
	}
	return c.Cache.GetOrFetch(ctx, key, ttl, dst, fetch)
}

func (c *Client) limiterFor(host string) *limiter {
	c.mu.Lock()
	defer c.mu.Unlock()
	if l, ok := c.limiters[host]; ok {
		return l
	}
	return c.limiters[""]
}

func backoff(attempt int, retryAfter string) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
		return min(time.Duration(secs)*time.Second, 2*time.Minute)
	}
	return time.Duration(1<<attempt) * time.Second
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func truncate(body []byte) string {
	const max = 500
	if len(body) > max {
		return string(body[:max]) + "…"
	}
	return string(body)
}

// limiter allows n requests in any period. Up to burst of them may go out at
// once after a quiet spell; the rest are spread evenly, so a person's search
// is not held back while a long import still stays within the limit.
type limiter struct {
	mu       sync.Mutex
	interval time.Duration // time to earn one request back
	burst    int
	next     time.Time // when the bucket is full again
}

func newLimiter(n int, per time.Duration) *limiter { return newBurstLimiter(n, per, 1) }

func newBurstLimiter(n int, per time.Duration, burst int) *limiter {
	// The burst comes out of the period's n, so burst + refill never exceeds it.
	return &limiter{interval: per / time.Duration(n-burst+1), burst: burst}
}

// wait blocks until a request that counts as cost requests may go out. A
// caller that gives up while waiting hands its place back.
func (l *limiter) wait(ctx context.Context, cost int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cost = max(cost, 1)
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	took := time.Duration(cost) * l.interval
	l.next = l.next.Add(took)
	d := l.next.Sub(now) - time.Duration(max(l.burst, cost))*l.interval
	l.mu.Unlock()
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		l.mu.Lock()
		l.next = l.next.Add(-took)
		l.mu.Unlock()
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
