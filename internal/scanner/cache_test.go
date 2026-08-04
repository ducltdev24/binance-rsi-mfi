package scanner

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ducltdev24/binance-rsi-mfi/internal/binance"
)

// memCache is an in-memory KlineCache that records how it was used.
type memCache struct {
	mu     sync.Mutex
	data   map[string][]binance.Kline
	loads  int
	saves  int
	failOn string // "load", "save" or ""
}

func newMemCache() *memCache {
	return &memCache{data: map[string][]binance.Kline{}}
}

func (m *memCache) key(symbol, interval string) string { return symbol + "|" + interval }

func (m *memCache) LoadKlines(_ context.Context, symbol, interval string, limit int) ([]binance.Kline, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loads++
	if m.failOn == "load" {
		return nil, errors.New("cache unavailable")
	}
	ks := m.data[m.key(symbol, interval)]
	if limit > 0 && len(ks) > limit {
		ks = ks[len(ks)-limit:]
	}
	return append([]binance.Kline(nil), ks...), nil
}

func (m *memCache) SaveKlines(_ context.Context, symbol, interval string, klines []binance.Kline) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	if m.failOn == "save" {
		return errors.New("cache unavailable")
	}
	m.data[m.key(symbol, interval)] = mergeKlines(m.data[m.key(symbol, interval)], klines, 0)
	return nil
}

func (m *memCache) counts() (loads, saves int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loads, m.saves
}

func TestScanWarmCacheSkipsBinanceEntirely(t *testing.T) {
	cache := newMemCache()
	cfg := testConfig()
	cfg.Cache = cache
	cfg.Symbols = []string{"FALLUSDT"}

	sc := newTestScanner(t, cfg)
	ctx := context.Background()

	markets, err := sc.Markets(ctx)
	if err != nil {
		t.Fatalf("Markets: %v", err)
	}

	first, err := sc.Scan(ctx, markets)
	if err != nil {
		t.Fatalf("first Scan: %v", err)
	}
	if len(first) != 1 {
		t.Fatalf("first scan: got %d results, want 1", len(first))
	}
	if _, saves := cache.counts(); saves != 1 {
		t.Fatalf("want the first scan to populate the cache, saves=%d", saves)
	}

	// The fake server's candles are hourly and the newest one is still open,
	// so a second scan must be served from the cache alone.
	second, err := sc.Scan(ctx, markets)
	if err != nil {
		t.Fatalf("second Scan: %v", err)
	}
	if len(second) != 1 {
		t.Fatalf("second scan: got %d results, want 1", len(second))
	}
	if _, saves := cache.counts(); saves != 1 {
		t.Errorf("second scan should not have refetched: saves=%d, want 1", saves)
	}
	if first[0].Intervals[0].RSI != second[0].Intervals[0].RSI {
		t.Errorf("cached scan gave a different RSI: %.4f vs %.4f",
			first[0].Intervals[0].RSI, second[0].Intervals[0].RSI)
	}
}

func TestScanSurvivesBrokenCache(t *testing.T) {
	for _, mode := range []string{"load", "save"} {
		t.Run(mode, func(t *testing.T) {
			cache := newMemCache()
			cache.failOn = mode

			var reported error
			cfg := testConfig()
			cfg.Cache = cache
			cfg.Symbols = []string{"FALLUSDT"}
			cfg.OnCacheError = func(err error) { reported = err }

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
			if len(results) != 1 || results[0].Bias != Long {
				t.Fatalf("got %+v, want one LONG result", results)
			}
			if reported == nil {
				t.Error("want the cache failure reported through OnCacheError")
			}
		})
	}
}

func TestHoldsCurrentCandle(t *testing.T) {
	now := time.Date(2026, 8, 4, 10, 30, 0, 0, time.UTC)

	mk := func(open time.Time) []binance.Kline {
		return []binance.Kline{{OpenTime: open}}
	}

	cases := []struct {
		name     string
		interval string
		klines   []binance.Kline
		want     bool
	}{
		{"holds the forming 1h candle", "1h", mk(now.Truncate(time.Hour)), true},
		{"only the previous 1h candle", "1h", mk(now.Truncate(time.Hour).Add(-time.Hour)), false},
		{"holds the forming 4h candle", "4h", mk(time.Date(2026, 8, 4, 8, 0, 0, 0, time.UTC)), true},
		{"previous 4h candle", "4h", mk(time.Date(2026, 8, 4, 4, 0, 0, 0, time.UTC)), false},
		{"holds today's daily candle", "1d", mk(time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC)), true},
		{"yesterday's daily candle", "1d", mk(time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)), false},
		{"monthly has no fixed length", "1M", mk(now), false},
		{"no candles at all", "1h", nil, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := holdsCurrentCandle(tc.klines, tc.interval, now); got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPeriodStartWeeklyOpensOnMonday(t *testing.T) {
	// 2026-08-04 is a Tuesday; its weekly candle opens Monday the 3rd.
	got, ok := binance.PeriodStart("1w", time.Date(2026, 8, 4, 10, 30, 0, 0, time.UTC))
	if !ok {
		t.Fatal("1w should have a fixed period")
	}
	want := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestMergeKlinesPrefersFreshAndKeepsTail(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 8, 4, h, 0, 0, 0, time.UTC) }

	cached := []binance.Kline{
		{OpenTime: at(1), Close: 10},
		{OpenTime: at(2), Close: 20},
		{OpenTime: at(3), Close: 30}, // was still forming when stored
	}
	fresh := []binance.Kline{
		{OpenTime: at(3), Close: 33}, // finished value
		{OpenTime: at(4), Close: 40},
	}

	got := mergeKlines(cached, fresh, 3)
	if len(got) != 3 {
		t.Fatalf("got %d candles, want 3", len(got))
	}
	if !got[0].OpenTime.Equal(at(2)) {
		t.Errorf("oldest kept candle is %v, want %v", got[0].OpenTime, at(2))
	}
	if got[1].Close != 33 {
		t.Errorf("the refetched candle should win: got %.0f, want 33", got[1].Close)
	}
	if got[2].Close != 40 {
		t.Errorf("newest candle is %.0f, want 40", got[2].Close)
	}
}
