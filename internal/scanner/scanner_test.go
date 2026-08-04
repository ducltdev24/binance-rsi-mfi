package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ducltdev24/binance-rsi-mfi/internal/binance"
	"github.com/ducltdev24/binance-rsi-mfi/internal/category"
	"github.com/ducltdev24/binance-rsi-mfi/internal/indicator"
	"github.com/ducltdev24/binance-rsi-mfi/internal/listing"
	"github.com/ducltdev24/binance-rsi-mfi/internal/marketcap"
)

// fakeBinance serves the three endpoints the scanner uses. FALLUSDT prints a
// strictly falling series (deeply oversold) and RISEUSDT a rising one.
func fakeBinance(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/exchangeInfo", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"symbols": []SymbolInfoJSON{
			{"FALLUSDT", "TRADING", "FALL", "USDT", true},
			{"RISEUSDT", "TRADING", "RISE", "USDT", true},
			{"NEWUSDT", "TRADING", "NEW", "USDT", true},     // listed today: too few candles
			{"QUIETUSDT", "TRADING", "QUIET", "USDT", true}, // filtered out: low volume
			{"USDCUSDT", "TRADING", "USDC", "USDT", true},   // filtered out: stablecoin
			{"HALTUSDT", "BREAK", "HALT", "USDT", true},     // filtered out: not trading
			{"ETHBTC", "TRADING", "ETH", "BTC", true},       // filtered out: wrong quote
		}})
	})
	mux.HandleFunc("/api/v3/ticker/24hr", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, []map[string]string{
			{"symbol": "FALLUSDT", "lastPrice": "10", "priceChangePercent": "-8.5", "quoteVolume": "50000000", "volume": "5000000"},
			{"symbol": "RISEUSDT", "lastPrice": "20", "priceChangePercent": "9.1", "quoteVolume": "90000000", "volume": "4500000"},
			{"symbol": "NEWUSDT", "lastPrice": "5", "priceChangePercent": "3.3", "quoteVolume": "30000000", "volume": "6000000"},
			{"symbol": "QUIETUSDT", "lastPrice": "1", "priceChangePercent": "0.1", "quoteVolume": "1000", "volume": "1000"},
			{"symbol": "USDCUSDT", "lastPrice": "1", "priceChangePercent": "0", "quoteVolume": "800000000", "volume": "800000000"},
		})
	})
	mux.HandleFunc("/api/v3/klines", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		symbol := q.Get("symbol")

		// A limit of 1 from the epoch is the listing-date probe.
		if q.Get("limit") == "1" && q.Get("startTime") == "1" {
			writeJSON(t, w, [][]any{oneKlineAt(listingDates[symbol])})
			return
		}
		// A freshly listed pair returns only a handful of candles.
		if strings.HasPrefix(symbol, "NEW") {
			writeJSON(t, w, buildKlines(5, false))
			return
		}
		rising := strings.HasPrefix(symbol, "RISE")
		writeJSON(t, w, buildKlines(60, rising))
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// SymbolInfoJSON mirrors the exchangeInfo field order for the fake server.
type SymbolInfoJSON struct {
	Symbol               string `json:"symbol"`
	Status               string `json:"status"`
	BaseAsset            string `json:"baseAsset"`
	QuoteAsset           string `json:"quoteAsset"`
	IsSpotTradingAllowed bool   `json:"isSpotTradingAllowed"`
}

// listingDates drives the fake server's listing-date probe. RISE is an old
// pair, FALL is a year old and NEW was listed days ago.
var listingDates = map[string]time.Time{
	"RISEUSDT": time.Now().AddDate(-5, 0, 0),
	"FALLUSDT": time.Now().AddDate(0, 0, -200),
	"NEWUSDT":  time.Now().AddDate(0, 0, -3),
}

func oneKlineAt(at time.Time) []any {
	ms := at.UnixMilli()
	return []any{ms, "1", "1", "1", "1", "1", ms + 86_399_999, "1", 1, "1", "1", "0"}
}

func buildKlines(n int, rising bool) [][]any {
	// Hourly candles ending with the one currently forming, like the real API:
	// -closed-only drops that last candle and keeps the n-1 closed ones.
	current := time.Now().UTC().Truncate(time.Hour)
	start := current.Add(-time.Duration(n-1) * time.Hour).UnixMilli()
	out := make([][]any, 0, n)
	price := 100.0
	for i := 0; i < n; i++ {
		if rising {
			price += 1
		} else {
			price -= 1
		}
		openTime := start + int64(i)*3_600_000
		out = append(out, []any{
			openTime,
			fmt.Sprintf("%.4f", price),
			fmt.Sprintf("%.4f", price+0.5),
			fmt.Sprintf("%.4f", price-0.5),
			fmt.Sprintf("%.4f", price),
			"1000",
			openTime + 3_599_999,
			"100000",
			42,
			"500", "50000", "0",
		})
	}
	return out
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode response: %v", err)
	}
}

func testConfig() Config {
	return Config{
		Quote:            "USDT",
		MinQuoteVolume:   1_000_000,
		ExcludeStable:    true,
		ExcludeLeveraged: true,
		Intervals:        []string{"1h"},
		KlineLimit:       60,
		ClosedOnly:       true,
		RSIPeriod:        14,
		MFIPeriod:        14,
		Smoothing:        indicator.Wilder,
		Thresholds:       DefaultThresholds(),
		Workers:          4,
		MinConfirm:       1,
	}
}

func newTestScanner(t *testing.T, cfg Config) *Scanner {
	t.Helper()
	srv := fakeBinance(t)
	client := binance.New(binance.WithBaseURL(srv.URL), binance.WithRequestsPerSecond(1000))
	sc, err := New(client, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return sc
}

func TestMarketsFiltering(t *testing.T) {
	sc := newTestScanner(t, testConfig())

	markets, err := sc.Markets(context.Background())
	if err != nil {
		t.Fatalf("Markets: %v", err)
	}
	got := make([]string, len(markets))
	for i, m := range markets {
		got[i] = m.Symbol
	}
	// Sorted by 24h quote volume, descending.
	want := []string{"RISEUSDT", "FALLUSDT", "NEWUSDT"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNewlyListedPairIsFlaggedNotFailed(t *testing.T) {
	cfg := testConfig()
	cfg.MinConfirm = 0 // keep pairs that produced no signal at all
	cfg.Symbols = []string{"NEWUSDT"}
	sc := newTestScanner(t, cfg)
	ctx := context.Background()

	markets, err := sc.Markets(ctx)
	if err != nil {
		t.Fatalf("Markets: %v", err)
	}
	results, err := sc.Scan(ctx, markets)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}

	iv := results[0].Intervals[0]
	if !iv.Insufficient {
		t.Errorf("want Insufficient=true for a pair with 5 candles, got err=%q", iv.Err)
	}
	if iv.Err == "" {
		t.Error("want the underlying error kept for the tooltip")
	}
	if results[0].Bias != Neutral || results[0].Confirmations != 0 {
		t.Errorf("got %s/%d, want NEUTRAL/0", results[0].Bias, results[0].Confirmations)
	}
}

func TestScanClassifiesBothSides(t *testing.T) {
	sc := newTestScanner(t, testConfig())
	ctx := context.Background()

	markets, err := sc.Markets(ctx)
	if err != nil {
		t.Fatalf("Markets: %v", err)
	}
	results, err := sc.Scan(ctx, markets)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}

	bySymbol := map[string]Result{}
	for _, r := range results {
		bySymbol[r.Symbol] = r
	}

	fall, ok := bySymbol["FALLUSDT"]
	if !ok {
		t.Fatal("FALLUSDT missing from results")
	}
	if fall.Bias != Long || fall.Score != 2 {
		t.Errorf("FALLUSDT: got %s score %d, want LONG score 2", fall.Bias, fall.Score)
	}
	if rsi := fall.Intervals[0].RSI; rsi > 5 {
		t.Errorf("FALLUSDT RSI: got %.2f, want deeply oversold", rsi)
	}

	rise, ok := bySymbol["RISEUSDT"]
	if !ok {
		t.Fatal("RISEUSDT missing from results")
	}
	if rise.Bias != Short || rise.Score != 2 {
		t.Errorf("RISEUSDT: got %s score %d, want SHORT score 2", rise.Bias, rise.Score)
	}
	if got := rise.TriggeredIntervals(); len(got) != 1 || got[0] != "1h" {
		t.Errorf("TriggeredIntervals: got %v, want [1h]", got)
	}
}

func TestCategoryFilterAndPriority(t *testing.T) {
	// FALL maps to no known asset, RISE neither; override the symbols so the
	// fake market has one platform coin and one unclassified coin.
	cfg := testConfig()
	sc := newTestScanner(t, cfg)
	ctx := context.Background()

	markets, err := sc.Markets(ctx)
	if err != nil {
		t.Fatalf("Markets: %v", err)
	}
	for _, m := range markets {
		if m.Category != category.Other {
			t.Errorf("%s: got category %q, want other", m.Symbol, m.Category)
		}
	}

	// Filtering to a sector nothing belongs to must fail loudly rather than
	// silently scanning everything.
	cfg = testConfig()
	cfg.Categories = []category.Category{category.Platform}
	sc = newTestScanner(t, cfg)
	if _, err := sc.Markets(ctx); err == nil {
		t.Error("want an error when no pair matches the category filter")
	}
}

func TestMarketCapEnrichmentAndFilters(t *testing.T) {
	caps := map[string]marketcap.Info{
		"RISE": {ID: "rise", MarketCap: 25e9, Rank: 3},   // large
		"FALL": {ID: "fall", MarketCap: 250e6, Rank: 90}, // small
		// NEW is deliberately absent: unknown tier.
	}

	t.Run("markets are enriched", func(t *testing.T) {
		cfg := testConfig()
		cfg.MarketCaps = caps
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		got := map[string]marketcap.Tier{}
		for _, m := range markets {
			got[m.Symbol] = m.Tier
		}
		want := map[string]marketcap.Tier{
			"RISEUSDT": marketcap.Large,
			"FALLUSDT": marketcap.Small,
			"NEWUSDT":  marketcap.Unknown,
		}
		for sym, tier := range want {
			if got[sym] != tier {
				t.Errorf("%s: got tier %q, want %q", sym, got[sym], tier)
			}
		}
	})

	t.Run("tier filter", func(t *testing.T) {
		cfg := testConfig()
		cfg.MarketCaps = caps
		cfg.Tiers = []marketcap.Tier{marketcap.Large}
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		if len(markets) != 1 || markets[0].Symbol != "RISEUSDT" {
			t.Fatalf("got %+v, want only RISEUSDT", markets)
		}
	})

	t.Run("min and max cap", func(t *testing.T) {
		cfg := testConfig()
		cfg.MarketCaps = caps
		cfg.MinMarketCap = 100e6
		cfg.MaxMarketCap = 1e9
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		if len(markets) != 1 || markets[0].Symbol != "FALLUSDT" {
			t.Fatalf("got %+v, want only FALLUSDT", markets)
		}
	})

	t.Run("pairs without data survive when no cap filter is set", func(t *testing.T) {
		cfg := testConfig()
		cfg.MarketCaps = caps
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		for _, m := range markets {
			if m.Symbol == "NEWUSDT" {
				return
			}
		}
		t.Error("NEWUSDT should not be dropped just for lacking market cap data")
	})

	t.Run("a max cap drops unknowns", func(t *testing.T) {
		cfg := testConfig()
		cfg.MarketCaps = caps
		cfg.MaxMarketCap = 1e12
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		for _, m := range markets {
			if m.Symbol == "NEWUSDT" {
				t.Error("an unknown market cap cannot satisfy a ceiling")
			}
		}
	})
}

// memListings is an in-memory ListingCache that counts how often it is used.
type memListings struct {
	mu    sync.Mutex
	data  map[string]time.Time
	loads int
	saves int
}

func newMemListings() *memListings {
	return &memListings{data: map[string]time.Time{}}
}

func (m *memListings) LoadListings(context.Context) (map[string]time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loads++
	out := make(map[string]time.Time, len(m.data))
	for k, v := range m.data {
		out[k] = v
	}
	return out, nil
}

func (m *memListings) SaveListings(_ context.Context, listed map[string]time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	for k, v := range listed {
		m.data[k] = v
	}
	return nil
}

func TestListingAgeResolutionAndFilters(t *testing.T) {
	t.Run("dates are resolved and classified", func(t *testing.T) {
		cache := newMemListings()
		cfg := testConfig()
		cfg.Listings = cache
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		got := map[string]listing.Class{}
		for _, m := range markets {
			got[m.Symbol] = m.Age
			if m.ListedAt.IsZero() {
				t.Errorf("%s: listing date not resolved", m.Symbol)
			}
		}
		want := map[string]listing.Class{
			"RISEUSDT": listing.Veteran,
			"FALLUSDT": listing.Recent,
			"NEWUSDT":  listing.New,
		}
		for sym, class := range want {
			if got[sym] != class {
				t.Errorf("%s: got age %q, want %q", sym, got[sym], class)
			}
		}
		if cache.saves != 1 {
			t.Errorf("resolved dates should be cached once, saves=%d", cache.saves)
		}
	})

	t.Run("a warm cache asks Binance for nothing", func(t *testing.T) {
		cache := newMemListings()
		cfg := testConfig()
		cfg.Listings = cache
		sc := newTestScanner(t, cfg)
		ctx := context.Background()

		if _, err := sc.Markets(ctx); err != nil {
			t.Fatalf("first Markets: %v", err)
		}
		if _, err := sc.Markets(ctx); err != nil {
			t.Fatalf("second Markets: %v", err)
		}
		if cache.saves != 1 {
			t.Errorf("second pass refetched listing dates: saves=%d, want 1", cache.saves)
		}
	})

	t.Run("age filter", func(t *testing.T) {
		cfg := testConfig()
		cfg.Listings = newMemListings()
		cfg.AgeClasses = []listing.Class{listing.New}
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		if len(markets) != 1 || markets[0].Symbol != "NEWUSDT" {
			t.Fatalf("got %+v, want only NEWUSDT", markets)
		}
	})

	t.Run("listed-after boundary", func(t *testing.T) {
		cfg := testConfig()
		cfg.Listings = newMemListings()
		cfg.ListedAfter = time.Now().AddDate(-1, 0, 0)
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		for _, m := range markets {
			if m.Symbol == "RISEUSDT" {
				t.Error("a five year old pair should not pass listed-after one year ago")
			}
		}
		if len(markets) != 2 {
			t.Errorf("got %d pairs, want FALLUSDT and NEWUSDT", len(markets))
		}
	})

	t.Run("no listing work without a cache or a filter", func(t *testing.T) {
		cfg := testConfig() // no Listings, no age filter, default sort
		sc := newTestScanner(t, cfg)

		markets, err := sc.Markets(context.Background())
		if err != nil {
			t.Fatalf("Markets: %v", err)
		}
		for _, m := range markets {
			if !m.ListedAt.IsZero() || m.Age != listing.UnknownAge {
				t.Errorf("%s: listing data resolved when nothing asked for it", m.Symbol)
			}
		}
	})
}

func TestSortModes(t *testing.T) {
	platform := Result{
		Market:        Market{Symbol: "SOLUSDT", Category: category.Platform, QuoteVolume: 10},
		Confirmations: 2, Score: 2,
	}
	meme := Result{
		Market:        Market{Symbol: "PEPEUSDT", Category: category.Meme, QuoteVolume: 99},
		Confirmations: 4, Score: 8,
	}
	otherPlatform := Result{
		Market:        Market{Symbol: "ADAUSDT", Category: category.Platform, QuoteVolume: 5},
		Confirmations: 4, Score: 4,
	}

	t.Run("signal ranks hits first, sector breaks ties", func(t *testing.T) {
		rs := []Result{platform, meme, otherPlatform}
		sortResults(rs, SortSignal)
		want := []string{"ADAUSDT", "PEPEUSDT", "SOLUSDT"}
		assertOrder(t, rs, want)
	})

	t.Run("category puts every platform coin on top", func(t *testing.T) {
		rs := []Result{meme, platform, otherPlatform}
		sortResults(rs, SortCategory)
		want := []string{"ADAUSDT", "SOLUSDT", "PEPEUSDT"}
		assertOrder(t, rs, want)
	})

	t.Run("listed ranks newest first, undated last", func(t *testing.T) {
		fresh := platform
		fresh.ListedAt = time.Now().AddDate(0, 0, -10)
		old := otherPlatform
		old.ListedAt = time.Now().AddDate(-4, 0, 0)
		undated := meme // ListedAt stays zero

		rs := []Result{old, undated, fresh}
		sortResults(rs, SortListed)
		assertOrder(t, rs, []string{"SOLUSDT", "ADAUSDT", "PEPEUSDT"})
	})

	t.Run("mcap ranks by market cap", func(t *testing.T) {
		big := platform
		big.MarketCap = 90e9
		mid := otherPlatform
		mid.MarketCap = 20e9
		small := meme
		small.MarketCap = 1e9

		rs := []Result{small, mid, big}
		sortResults(rs, SortMarketCap)
		assertOrder(t, rs, []string{"SOLUSDT", "ADAUSDT", "PEPEUSDT"})
	})
}

func sortResults(rs []Result, mode SortMode) {
	sort.SliceStable(rs, lessFunc(rs, mode))
}

func assertOrder(t *testing.T, rs []Result, want []string) {
	t.Helper()
	for i, sym := range want {
		if rs[i].Symbol != sym {
			got := make([]string, len(rs))
			for j, r := range rs {
				got[j] = r.Symbol
			}
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestParseSortMode(t *testing.T) {
	for in, want := range map[string]SortMode{"": SortSignal, "signal": SortSignal, "CATEGORY": SortCategory} {
		got, err := ParseSortMode(in)
		if err != nil || got != want {
			t.Errorf("ParseSortMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseSortMode("volume"); err == nil {
		t.Error("want an error for an unknown sort mode")
	}
}

func TestScanSideFilter(t *testing.T) {
	cfg := testConfig()
	cfg.Side = Long
	sc := newTestScanner(t, cfg)
	ctx := context.Background()

	markets, err := sc.Markets(ctx)
	if err != nil {
		t.Fatalf("Markets: %v", err)
	}
	results, err := sc.Scan(ctx, markets)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(results) != 1 || results[0].Symbol != "FALLUSDT" {
		t.Fatalf("got %+v, want only FALLUSDT", results)
	}
}

func TestExplicitSymbols(t *testing.T) {
	cfg := testConfig()
	cfg.Symbols = []string{"riseusdt"} // case-insensitive, ignores volume filters
	sc := newTestScanner(t, cfg)

	markets, err := sc.Markets(context.Background())
	if err != nil {
		t.Fatalf("Markets: %v", err)
	}
	if len(markets) != 1 || markets[0].Symbol != "RISEUSDT" {
		t.Fatalf("got %+v, want [RISEUSDT]", markets)
	}

	cfg.Symbols = []string{"NOPEUSDT"}
	sc = newTestScanner(t, cfg)
	if _, err := sc.Markets(context.Background()); err == nil {
		t.Error("want error for an unknown symbol")
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	client := binance.New()

	cfg := testConfig()
	cfg.KlineLimit = 5 // below rsi/mfi warm-up
	if _, err := New(client, cfg); err == nil {
		t.Error("want error when klines is too small for the periods")
	}

	cfg = testConfig()
	cfg.Intervals = nil
	if _, err := New(client, cfg); err == nil {
		t.Error("want error when no interval is given")
	}

	cfg = testConfig()
	cfg.Thresholds.RSILow = 90
	if _, err := New(client, cfg); err == nil {
		t.Error("want error for inverted RSI thresholds")
	}
}
