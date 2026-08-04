// Package binance is a tiny read-only client for the Binance public spot
// market-data endpoints. No API key is needed for any call used here.
package binance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// DefaultBaseURL is the main REST host. If it is geo-blocked for you, the
// public market-data mirror https://data-api.binance.vision serves the same
// /api/v3 read-only endpoints.
const DefaultBaseURL = "https://api.binance.com"

const maxBodySize = 64 << 20 // exchangeInfo is a few MB

// Client talks to the Binance REST API with a client-side rate limit and
// retries on 429/418/5xx.
type Client struct {
	baseURL  string
	httpc    *http.Client
	limiter  *Limiter
	maxRetry int
}

// Option customises a Client.
type Option func(*Client)

// WithBaseURL overrides the REST host.
func WithBaseURL(u string) Option {
	return func(c *Client) {
		if u != "" {
			c.baseURL = u
		}
	}
}

// WithRequestsPerSecond caps the outgoing request rate. Binance allows a
// generous weight budget per minute; ~20 rps keeps a full-market scan well
// inside it.
func WithRequestsPerSecond(rps float64) Option {
	return func(c *Client) {
		if rps > 0 {
			c.limiter = NewLimiter(rps)
		}
	}
}

// WithHTTPClient replaces the underlying http.Client.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.httpc = h
		}
	}
}

// WithMaxRetries sets how many times a failed request is retried.
func WithMaxRetries(n int) Option {
	return func(c *Client) {
		if n >= 0 {
			c.maxRetry = n
		}
	}
}

// New builds a Client with sane defaults.
func New(opts ...Option) *Client {
	c := &Client{
		baseURL:  DefaultBaseURL,
		httpc:    &http.Client{Timeout: 30 * time.Second},
		limiter:  NewLimiter(20),
		maxRetry: 3,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// ExchangeInfo returns every symbol known to the exchange.
func (c *Client) ExchangeInfo(ctx context.Context) ([]SymbolInfo, error) {
	var resp exchangeInfoResponse
	if err := c.get(ctx, "/api/v3/exchangeInfo", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Symbols, nil
}

// Tickers24h returns the rolling 24h statistics for every symbol.
func (c *Client) Tickers24h(ctx context.Context) ([]Ticker24h, error) {
	var out []Ticker24h
	if err := c.get(ctx, "/api/v3/ticker/24hr", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Klines returns up to limit candles for symbol/interval, oldest first.
func (c *Client) Klines(ctx context.Context, symbol, interval string, limit int) ([]Kline, error) {
	return c.KlinesFrom(ctx, symbol, interval, 0, limit)
}

// KlinesFrom returns candles for symbol/interval starting at startMs (a Unix
// millisecond timestamp, inclusive), oldest first. A startMs of 0 asks for the
// most recent limit candles instead. Passing the open time of the newest
// candle already held refreshes it and appends whatever came after.
func (c *Client) KlinesFrom(ctx context.Context, symbol, interval string, startMs int64, limit int) ([]Kline, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	q := url.Values{
		"symbol":   {symbol},
		"interval": {interval},
		"limit":    {strconv.Itoa(limit)},
	}
	if startMs > 0 {
		q.Set("startTime", strconv.FormatInt(startMs, 10))
	}
	var out []Kline
	if err := c.get(ctx, "/api/v3/klines", q, &out); err != nil {
		return nil, fmt.Errorf("%s %s: %w", symbol, interval, err)
	}
	return out, nil
}

// intervalDurations maps the fixed-length kline intervals to their period.
// "1M" is deliberately absent: calendar months vary in length, so callers that
// need an exact period must treat it as unknown.
var intervalDurations = map[string]time.Duration{
	"1s": time.Second,
	"1m": time.Minute, "3m": 3 * time.Minute, "5m": 5 * time.Minute,
	"15m": 15 * time.Minute, "30m": 30 * time.Minute,
	"1h": time.Hour, "2h": 2 * time.Hour, "4h": 4 * time.Hour,
	"6h": 6 * time.Hour, "8h": 8 * time.Hour, "12h": 12 * time.Hour,
	"1d": 24 * time.Hour, "3d": 72 * time.Hour, "1w": 7 * 24 * time.Hour,
}

// IntervalDuration returns the length of one candle of the given interval.
// The second result is false for intervals with no fixed length ("1M").
func IntervalDuration(interval string) (time.Duration, bool) {
	d, ok := intervalDurations[interval]
	return d, ok
}

// PeriodStart returns the open time of the candle that is forming at now.
// Binance aligns candles to the Unix epoch in UTC, except for 1w which opens
// on Monday and 3d which counts from the epoch.
func PeriodStart(interval string, now time.Time) (time.Time, bool) {
	d, ok := IntervalDuration(interval)
	if !ok {
		return time.Time{}, false
	}
	offset := int64(0)
	if interval == "1w" {
		// The epoch was a Thursday and weekly candles open on Monday, so the
		// first aligned boundary is 1970-01-05.
		offset = int64(4 * 24 * time.Hour / time.Millisecond)
	}
	period := int64(d / time.Millisecond)
	ms := now.UTC().UnixMilli() - offset
	return time.UnixMilli(ms - ms%period + offset).UTC(), true
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	endpoint := c.baseURL + path
	if len(q) > 0 {
		endpoint += "?" + q.Encode()
	}

	var lastErr error
	for attempt := 0; attempt <= c.maxRetry; attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, backoff(attempt)); err != nil {
				return err
			}
		}
		if err := c.limiter.Wait(ctx); err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")

		resp, err := c.httpc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = err
			continue
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodySize))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, out); err != nil {
				return fmt.Errorf("decode %s: %w", path, err)
			}
			return nil
		}

		apiErr := &APIError{StatusCode: resp.StatusCode, Endpoint: path, Body: string(body)}
		_ = json.Unmarshal(body, apiErr)
		lastErr = apiErr

		// 429 = rate limited, 418 = IP auto-banned, 5xx = transient.
		retryable := resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode == http.StatusTeapot ||
			resp.StatusCode >= 500
		if !retryable {
			return apiErr
		}
		if d := retryAfter(resp); d > 0 {
			if err := sleepCtx(ctx, d); err != nil {
				return err
			}
		}
	}
	return lastErr
}

func retryAfter(resp *http.Response) time.Duration {
	v := resp.Header.Get("Retry-After")
	if v == "" {
		return 0
	}
	secs, err := strconv.Atoi(v)
	if err != nil || secs <= 0 {
		return 0
	}
	if secs > 120 {
		secs = 120
	}
	return time.Duration(secs) * time.Second
}

func backoff(attempt int) time.Duration {
	d := time.Duration(math.Pow(2, float64(attempt))) * 250 * time.Millisecond
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Limiter paces calls to at most rps requests per second across goroutines.
type Limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

// NewLimiter returns a limiter allowing rps requests per second.
func NewLimiter(rps float64) *Limiter {
	if rps <= 0 {
		rps = 1
	}
	return &Limiter{interval: time.Duration(float64(time.Second) / rps)}
}

// Wait blocks until the caller is allowed to issue a request.
func (l *Limiter) Wait(ctx context.Context) error {
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	wait := l.next.Sub(now)
	l.next = l.next.Add(l.interval)
	l.mu.Unlock()
	return sleepCtx(ctx, wait)
}
