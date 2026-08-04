// Command scanner searches Binance spot pairs quoted in USDT and reports the
// ones whose RSI and MFI are in oversold or overbought territory.
//
//	go run ./cmd/scanner                       # scan every liquid USDT pair
//	go run ./cmd/scanner -symbols BTCUSDT,ETHUSDT
//	go run ./cmd/scanner -min-confirm 2 -side long -format csv -out signals.csv
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ducltdev24/binance-rsi-mfi/internal/binance"
	"github.com/ducltdev24/binance-rsi-mfi/internal/category"
	"github.com/ducltdev24/binance-rsi-mfi/internal/indicator"
	"github.com/ducltdev24/binance-rsi-mfi/internal/listing"
	"github.com/ducltdev24/binance-rsi-mfi/internal/marketcap"
	"github.com/ducltdev24/binance-rsi-mfi/internal/report"
	"github.com/ducltdev24/binance-rsi-mfi/internal/scanner"
	"github.com/ducltdev24/binance-rsi-mfi/internal/store"
)

type options struct {
	baseURL string
	quote   string
	symbols string

	intervals  string
	klines     int
	closedOnly bool

	rsiPeriod int
	mfiPeriod int
	smoothing string
	rsiLow    float64
	rsiHigh   float64
	mfiLow    float64
	mfiHigh   float64

	categories       string
	sortBy           string
	minVolume        float64
	top              int
	includeStable    bool
	includeLeveraged bool

	ages         string
	listedAfter  string
	listedBefore string
	tiers        string
	minMarketCap float64
	maxMarketCap float64
	mcapPages    int
	mcapTTL      time.Duration
	coingeckoKey string

	workers    int
	rps        float64
	minConfirm int
	side       string
	timeout    time.Duration

	format string
	out    string
	watch  time.Duration
	quiet  bool

	mysqlDSN string
}

func main() {
	if err := run(); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "stopped")
			return
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	var o options
	fs := flag.NewFlagSet("scanner", flag.ContinueOnError)

	fs.StringVar(&o.baseURL, "base-url", binance.DefaultBaseURL, "Binance REST host (try https://data-api.binance.vision if the main host is blocked)")
	fs.StringVar(&o.quote, "quote", "USDT", "quote asset to scan")
	fs.StringVar(&o.symbols, "symbols", "", "comma-separated pairs to check instead of scanning the market, e.g. BTCUSDT,ETHUSDT")

	fs.StringVar(&o.intervals, "intervals", "15m,1h,4h,1d", "comma-separated kline intervals")
	fs.IntVar(&o.klines, "klines", 200, "candles fetched per interval (max 1000)")
	fs.BoolVar(&o.closedOnly, "closed-only", true, "ignore the candle that is still forming")

	fs.IntVar(&o.rsiPeriod, "rsi-period", 14, "RSI period")
	fs.IntVar(&o.mfiPeriod, "mfi-period", 14, "MFI period")
	fs.StringVar(&o.smoothing, "smoothing", "wilder", "RSI smoothing: wilder (TradingView) or sma")
	fs.Float64Var(&o.rsiLow, "rsi-low", 30, "RSI oversold level")
	fs.Float64Var(&o.rsiHigh, "rsi-high", 70, "RSI overbought level")
	fs.Float64Var(&o.mfiLow, "mfi-low", 20, "MFI oversold level")
	fs.Float64Var(&o.mfiHigh, "mfi-high", 80, "MFI overbought level")

	fs.StringVar(&o.categories, "category", "", "keep only these sectors, comma separated: platform, defi, infra, ai, gaming, meme, stock, other (empty = all)")
	fs.StringVar(&o.sortBy, "sort", "signal", "ranking: signal (hits first, sector breaks ties) or category (platform coins first)")
	fs.Float64Var(&o.minVolume, "min-volume", 0, "minimum 24h quote volume to include a pair (0 = every pair)")
	fs.IntVar(&o.top, "top", 0, "keep only the N most traded pairs (0 = no limit)")
	fs.StringVar(&o.ages, "age", "", "keep only these listing ages, comma separated: new (<90d), recent (<1y), established (<3y), veteran, unknown")
	fs.StringVar(&o.listedAfter, "listed-after", "", "keep pairs listed on or after this date (YYYY-MM-DD)")
	fs.StringVar(&o.listedBefore, "listed-before", "", "keep pairs listed before this date (YYYY-MM-DD)")
	fs.StringVar(&o.tiers, "tier", "", "keep only these market cap tiers, comma separated: large, mid, small, micro, unknown")
	fs.Float64Var(&o.minMarketCap, "min-mcap", 0, "minimum market cap in USD, e.g. 1e9 (0 = no floor)")
	fs.Float64Var(&o.maxMarketCap, "max-mcap", 0, "maximum market cap in USD (0 = no ceiling)")
	fs.IntVar(&o.mcapPages, "mcap-pages", 8, "CoinGecko pages of 250 coins to fetch when refreshing market caps")
	fs.DurationVar(&o.mcapTTL, "mcap-ttl", 12*time.Hour, "how long cached market caps stay fresh (0 = never refresh, use whatever is cached)")
	fs.StringVar(&o.coingeckoKey, "coingecko-key", os.Getenv("COINGECKO_API_KEY"), "CoinGecko demo API key, which lifts the free rate limit")
	fs.BoolVar(&o.includeStable, "include-stable", false, "include stablecoin pairs such as USDCUSDT")
	fs.BoolVar(&o.includeLeveraged, "include-leveraged", false, "include leveraged tokens such as BTCUPUSDT")

	fs.IntVar(&o.workers, "workers", 8, "concurrent symbol workers")
	fs.Float64Var(&o.rps, "rps", 25, "max Binance requests per second")
	fs.IntVar(&o.minConfirm, "min-confirm", 1, "minimum number of intervals that must agree")
	fs.StringVar(&o.side, "side", "both", "filter results: long, short or both")
	fs.DurationVar(&o.timeout, "timeout", 5*time.Minute, "timeout for a single scan cycle")

	fs.StringVar(&o.format, "format", "table", "output format: table, json or csv")
	fs.StringVar(&o.out, "out", "", "write output to this file instead of stdout")
	fs.DurationVar(&o.watch, "watch", 0, "rescan on this interval, e.g. 5m (0 = run once)")
	fs.BoolVar(&o.quiet, "quiet", false, "hide progress output")
	fs.StringVar(&o.mysqlDSN, "mysql", os.Getenv("MYSQL_DSN"), "MySQL DSN to cache candles between runs (empty = no cache)")

	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Scan Binance spot pairs for RSI/MFI oversold and overbought setups.")
		fmt.Fprintf(os.Stderr, "\nUsage: %s [flags]\n\nFlags:\n", fs.Name())
		fs.PrintDefaults()
	}
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	cfg, format, err := o.build()
	if err != nil {
		return err
	}

	if !o.quiet {
		cfg.Progress = func(done, total int, symbol string) {
			fmt.Fprintf(os.Stderr, "\r  %d/%d  %-14s", done, total, symbol)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var db *store.DB
	if o.mysqlDSN != "" {
		db, err = store.Open(ctx, o.mysqlDSN)
		if err != nil {
			return err
		}
		defer db.Close()

		cfg.Cache = db
		cfg.Listings = db
		cfg.OnCacheError = warnOnce()
		if !o.quiet {
			if st, err := db.Stats(ctx); err == nil {
				fmt.Fprintf(os.Stderr, "mysql cache: %d candles for %d pairs, %d market caps, %d listing dates\n",
					st.Klines, st.Pairs, st.MarketCaps, st.Listings)
			}
		}
	}

	cfg.MarketCaps, err = loadMarketCaps(ctx, o, db, cfg)
	if err != nil {
		return err
	}

	client := binance.New(
		binance.WithBaseURL(o.baseURL),
		binance.WithRequestsPerSecond(o.rps),
	)
	sc, err := scanner.New(client, cfg)
	if err != nil {
		return err
	}

	for {
		if err := cycle(ctx, sc, o, cfg, format); err != nil {
			if o.watch == 0 || ctx.Err() != nil {
				return err
			}
			fmt.Fprintln(os.Stderr, "scan failed:", err)
		}
		if o.watch == 0 {
			return nil
		}
		if !o.quiet {
			fmt.Fprintf(os.Stderr, "\nnext scan in %s (ctrl+c to stop)\n\n", o.watch)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(o.watch):
		}
	}
}

func (o options) build() (scanner.Config, report.Format, error) {
	var cfg scanner.Config

	format, err := report.ParseFormat(o.format)
	if err != nil {
		return cfg, "", err
	}
	smoothing, err := indicator.ParseSmoothing(o.smoothing)
	if err != nil {
		return cfg, "", err
	}
	side, err := scanner.ParseDirection(o.side)
	if err != nil {
		return cfg, "", err
	}
	categories, err := category.ParseList(o.categories)
	if err != nil {
		return cfg, "", err
	}
	sortMode, err := scanner.ParseSortMode(o.sortBy)
	if err != nil {
		return cfg, "", err
	}
	tiers, err := marketcap.ParseTierList(o.tiers)
	if err != nil {
		return cfg, "", err
	}
	ages, err := listing.ParseList(o.ages)
	if err != nil {
		return cfg, "", err
	}
	listedAfter, err := listing.ParseDate(o.listedAfter)
	if err != nil {
		return cfg, "", err
	}
	listedBefore, err := listing.ParseDate(o.listedBefore)
	if err != nil {
		return cfg, "", err
	}
	intervals := splitList(o.intervals)
	if len(intervals) == 0 {
		return cfg, "", errors.New("-intervals must not be empty")
	}
	for _, iv := range intervals {
		if !validIntervals[iv] {
			return cfg, "", fmt.Errorf("invalid interval %q", iv)
		}
	}
	if o.klines > 1000 {
		return cfg, "", errors.New("-klines cannot exceed 1000 (Binance limit)")
	}

	cfg = scanner.Config{
		Quote:            o.quote,
		Symbols:          splitList(o.symbols),
		Categories:       categories,
		Tiers:            tiers,
		MinMarketCap:     o.minMarketCap,
		MaxMarketCap:     o.maxMarketCap,
		AgeClasses:       ages,
		ListedAfter:      listedAfter,
		ListedBefore:     listedBefore,
		MinQuoteVolume:   o.minVolume,
		TopN:             o.top,
		ExcludeStable:    !o.includeStable,
		ExcludeLeveraged: !o.includeLeveraged,
		Intervals:        intervals,
		KlineLimit:       o.klines,
		ClosedOnly:       o.closedOnly,
		RSIPeriod:        o.rsiPeriod,
		MFIPeriod:        o.mfiPeriod,
		Smoothing:        smoothing,
		Thresholds: scanner.Thresholds{
			RSILow:  o.rsiLow,
			RSIHigh: o.rsiHigh,
			MFILow:  o.mfiLow,
			MFIHigh: o.mfiHigh,
		},
		Workers:    o.workers,
		MinConfirm: o.minConfirm,
		Side:       side,
		Sort:       sortMode,
	}
	return cfg, format, nil
}

func cycle(ctx context.Context, sc *scanner.Scanner, o options, cfg scanner.Config, format report.Format) error {
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	started := time.Now()
	if !o.quiet {
		fmt.Fprintln(os.Stderr, "loading markets...")
	}
	markets, err := sc.Markets(ctx)
	if err != nil {
		return err
	}
	if !o.quiet {
		fmt.Fprintf(os.Stderr, "scanning %d pair(s) x %d interval(s)...\n", len(markets), len(cfg.Intervals))
	}

	results, err := sc.Scan(ctx, markets)
	if err != nil {
		return err
	}
	if !o.quiet {
		fmt.Fprintf(os.Stderr, "\r%s\r\n", strings.Repeat(" ", 40))
	}

	meta := report.Meta{
		Intervals:  cfg.Intervals,
		Thresholds: cfg.Thresholds,
		RSIPeriod:  cfg.RSIPeriod,
		MFIPeriod:  cfg.MFIPeriod,
		Smoothing:  cfg.Smoothing.String(),
		Scanned:    len(markets),
		StartedAt:  started,
		Elapsed:    time.Since(started),
	}

	if o.out == "" {
		w := bufio.NewWriter(os.Stdout)
		if err := report.Render(w, format, results, meta); err != nil {
			return err
		}
		return w.Flush()
	}

	f, err := os.Create(o.out)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	if err := report.Render(w, format, results, meta); err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d result(s) written to %s\n", len(results), o.out)
	return nil
}

// loadMarketCaps resolves the market cap snapshot for this run.
//
// With MySQL the snapshot is cached and only refetched once per -mcap-ttl.
// Without it there is nowhere to cache, and CoinGecko's free tier takes about
// two minutes for the full list, so the fetch only happens when a market-cap
// filter or sort actually needs the numbers.
func loadMarketCaps(ctx context.Context, o options, db *store.DB, cfg scanner.Config) (map[string]marketcap.Info, error) {
	needed := len(cfg.Tiers) > 0 || cfg.MinMarketCap > 0 || cfg.MaxMarketCap > 0 || cfg.Sort == scanner.SortMarketCap

	var cached map[string]marketcap.Info
	var age time.Time
	if db != nil {
		var err error
		cached, age, err = db.LoadMarketCaps(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "market caps unavailable:", err)
			cached = nil
		}
	}

	fresh := len(cached) > 0 && o.mcapTTL > 0 && time.Since(age) < o.mcapTTL
	switch {
	case fresh:
		return cached, nil
	case o.mcapTTL == 0:
		// Refresh disabled: use whatever is cached, even if it is old.
		return cached, nil
	case db == nil && !needed:
		if !o.quiet {
			fmt.Fprintln(os.Stderr, "market caps skipped (no -mysql to cache them); pass -tier/-min-mcap or -sort mcap to fetch anyway")
		}
		return nil, nil
	}

	if !o.quiet {
		fmt.Fprintf(os.Stderr, "fetching market caps from CoinGecko (%d pages)...\n", o.mcapPages)
	}
	cg := marketcap.New(marketcap.WithAPIKey(o.coingeckoKey))
	onPage := func(done, total int) {}
	if !o.quiet {
		onPage = func(done, total int) { fmt.Fprintf(os.Stderr, "\r  page %d/%d", done, total) }
	}

	caps, err := cg.Fetch(ctx, o.mcapPages, onPage)
	if !o.quiet {
		fmt.Fprintln(os.Stderr)
	}
	if err != nil {
		// A CoinGecko outage must not block the scan unless the run depends on
		// the numbers.
		if needed && len(cached) == 0 {
			return nil, fmt.Errorf("market cap filter requested but CoinGecko failed: %w", err)
		}
		fmt.Fprintln(os.Stderr, "market caps not refreshed:", err)
		return cached, nil
	}

	if db != nil {
		if err := db.SaveMarketCaps(ctx, caps); err != nil {
			fmt.Fprintln(os.Stderr, "market caps not cached:", err)
		}
	}
	return caps, nil
}

// warnOnce reports the first cache failure and stays quiet afterwards: when
// MySQL is down every symbol fails, and one line is enough to explain it.
func warnOnce() func(error) {
	var once sync.Once
	return func(err error) {
		once.Do(func() {
			fmt.Fprintf(os.Stderr, "\rcache disabled for this run: %v\n", err)
		})
	}
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var validIntervals = map[string]bool{
	"1s": true, "1m": true, "3m": true, "5m": true, "15m": true, "30m": true,
	"1h": true, "2h": true, "4h": true, "6h": true, "8h": true, "12h": true,
	"1d": true, "3d": true, "1w": true, "1M": true,
}
