// Package marketcap fetches circulating market capitalisation from CoinGecko.
//
// Binance's own API has no supply data, so market cap has to come from
// elsewhere. CoinGecko's free tier needs no key but tolerates only about three
// requests per minute, so callers are expected to cache the result (see
// internal/store) rather than refetch per scan.
package marketcap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the public CoinGecko API.
const DefaultBaseURL = "https://api.coingecko.com/api/v3"

// coinsPerPage is CoinGecko's maximum page size.
const coinsPerPage = 250

// Info is what we keep about one asset.
type Info struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	MarketCap   float64 `json:"market_cap"`
	Rank        int     `json:"rank"`
	FDV         float64 `json:"fdv,omitempty"`
	Circulating float64 `json:"circulating_supply,omitempty"`
}

// Tier is a coarse market-cap bucket.
type Tier string

const (
	// Large is 10B and above.
	Large Tier = "large"
	// Mid is 1B to 10B.
	Mid Tier = "mid"
	// Small is 100M to 1B.
	Small Tier = "small"
	// Micro is below 100M.
	Micro Tier = "micro"
	// Unknown means no market-cap data was found for the asset. Binance's
	// tokenised equities and several delisted-elsewhere alts land here.
	Unknown Tier = "unknown"
)

// Tier boundaries in USD.
const (
	LargeFloor = 10e9
	MidFloor   = 1e9
	SmallFloor = 100e6
)

var tierOrder = []Tier{Large, Mid, Small, Micro, Unknown}

// Tiers returns every tier from largest to smallest.
func Tiers() []Tier { return append([]Tier(nil), tierOrder...) }

// TierOf buckets a market cap. A non-positive value is Unknown.
func TierOf(marketCap float64) Tier {
	switch {
	case marketCap <= 0:
		return Unknown
	case marketCap >= LargeFloor:
		return Large
	case marketCap >= MidFloor:
		return Mid
	case marketCap >= SmallFloor:
		return Small
	default:
		return Micro
	}
}

// String returns the tier slug.
func (t Tier) String() string { return string(t) }

// ParseTier converts a CLI or query value into a Tier.
func ParseTier(s string) (Tier, error) {
	t := Tier(strings.ToLower(strings.TrimSpace(s)))
	for _, known := range tierOrder {
		if t == known {
			return t, nil
		}
	}
	return "", fmt.Errorf("unknown market cap tier %q (want large, mid, small, micro or unknown)", s)
}

// ParseTierList converts a comma-separated list of tiers.
func ParseTierList(s string) ([]Tier, error) {
	var out []Tier
	for _, part := range strings.Split(s, ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		t, err := ParseTier(part)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// Client fetches market caps from CoinGecko.
type Client struct {
	baseURL string
	apiKey  string
	httpc   *http.Client
	// pause separates page requests. The free tier throttles hard, so the
	// default is deliberately slow; an API key relaxes it.
	pause    time.Duration
	maxRetry int
}

// Option customises a Client.
type Option func(*Client)

// WithBaseURL overrides the API host, mainly for tests.
func WithBaseURL(u string) Option {
	return func(c *Client) {
		if u != "" {
			c.baseURL = strings.TrimRight(u, "/")
		}
	}
}

// WithAPIKey supplies a CoinGecko demo key, which lifts the rate limit to
// roughly 30 requests per minute.
func WithAPIKey(key string) Option {
	return func(c *Client) {
		if key != "" {
			c.apiKey = key
			c.pause = 2500 * time.Millisecond
		}
	}
}

// WithPause overrides the delay between page requests.
func WithPause(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.pause = d
		}
	}
}

// New builds a Client.
func New(opts ...Option) *Client {
	c := &Client{
		baseURL:  DefaultBaseURL,
		httpc:    &http.Client{Timeout: 30 * time.Second},
		pause:    15 * time.Second,
		maxRetry: 3,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Fetch returns market caps for the top pages*250 coins, keyed by upper-cased
// ticker. Tickers are not unique across CoinGecko, so the highest ranked coin
// wins — which is what someone reading "UNI" on Binance means.
//
// onPage, if set, is called after each page with the pages fetched so far.
func (c *Client) Fetch(ctx context.Context, pages int, onPage func(done, total int)) (map[string]Info, error) {
	if pages < 1 {
		pages = 1
	}

	out := make(map[string]Info, pages*coinsPerPage)
	for page := 1; page <= pages; page++ {
		if page > 1 {
			if err := sleepCtx(ctx, c.pause); err != nil {
				return nil, err
			}
		}
		coins, err := c.fetchPage(ctx, page)
		if err != nil {
			// Partial data beats none: a rate limit on page 6 should not throw
			// away the first 1250 coins.
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		for _, coin := range coins {
			if coin.MarketCap <= 0 || coin.Symbol == "" {
				continue
			}
			symbol := strings.ToUpper(coin.Symbol)
			if prev, seen := out[symbol]; seen && betterRank(prev.Rank, coin.MarketCapRank) {
				continue
			}
			out[symbol] = Info{
				ID:          coin.ID,
				Name:        coin.Name,
				MarketCap:   coin.MarketCap,
				Rank:        coin.MarketCapRank,
				FDV:         coin.FDV,
				Circulating: coin.Circulating,
			}
		}
		if onPage != nil {
			onPage(page, pages)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("marketcap: no coins returned")
	}
	return out, nil
}

// betterRank reports whether the rank we already stored beats the candidate.
// Rank 0 means CoinGecko did not rank the coin, so it always loses.
func betterRank(have, candidate int) bool {
	if have <= 0 {
		return false
	}
	if candidate <= 0 {
		return true
	}
	return have <= candidate
}

type coinMarket struct {
	ID             string  `json:"id"`
	Symbol         string  `json:"symbol"`
	Name           string  `json:"name"`
	MarketCap      float64 `json:"market_cap"`
	MarketCapRank  int     `json:"market_cap_rank"`
	FDV            float64 `json:"fully_diluted_valuation"`
	Circulating    float64 `json:"circulating_supply"`
	CurrentPriceNA float64 `json:"current_price"`
}

func (c *Client) fetchPage(ctx context.Context, page int) ([]coinMarket, error) {
	q := url.Values{
		"vs_currency": {"usd"},
		"order":       {"market_cap_desc"},
		"per_page":    {strconv.Itoa(coinsPerPage)},
		"page":        {strconv.Itoa(page)},
		"sparkline":   {"false"},
	}
	endpoint := c.baseURL + "/coins/markets?" + q.Encode()

	var lastErr error
	for attempt := 0; attempt <= c.maxRetry; attempt++ {
		if attempt > 0 {
			// CoinGecko's free tier resets per minute, so back off generously.
			if err := sleepCtx(ctx, time.Duration(attempt)*20*time.Second); err != nil {
				return nil, err
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		if c.apiKey != "" {
			req.Header.Set("x-cg-demo-api-key", c.apiKey)
		}

		resp, err := c.httpc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		switch {
		case resp.StatusCode == http.StatusOK:
			var coins []coinMarket
			if err := json.Unmarshal(body, &coins); err != nil {
				return nil, fmt.Errorf("marketcap: decode page %d: %w", page, err)
			}
			return coins, nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			lastErr = fmt.Errorf("marketcap: page %d: http %d", page, resp.StatusCode)
		default:
			return nil, fmt.Errorf("marketcap: page %d: http %d: %s", page, resp.StatusCode, snippet(body))
		}
	}
	return nil, lastErr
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

func snippet(b []byte) string {
	s := string(b)
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}
