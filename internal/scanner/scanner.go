// Package scanner fetches candles for a set of Binance pairs, computes RSI and
// MFI on every requested interval and ranks the pairs by how many intervals
// agree on an oversold/overbought reading.
package scanner

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ducltdev24/binance-rsi-mfi/internal/binance"
	"github.com/ducltdev24/binance-rsi-mfi/internal/category"
	"github.com/ducltdev24/binance-rsi-mfi/internal/indicator"
	"github.com/ducltdev24/binance-rsi-mfi/internal/listing"
	"github.com/ducltdev24/binance-rsi-mfi/internal/marketcap"
)

// Config drives a scan.
type Config struct {
	// Market selection.
	Quote            string              // quote asset, e.g. "USDT"
	Symbols          []string            // explicit pairs; when set, the filters below are skipped
	Categories       []category.Category // keep only these sectors (empty = all)
	MinQuoteVolume   float64             // minimum 24h quote volume
	TopN             int                 // keep only the N most traded pairs (0 = no limit)
	ExcludeStable    bool                // drop stablecoin/stablecoin pairs such as USDCUSDT
	ExcludeLeveraged bool                // drop leveraged tokens such as BTCUPUSDT

	// Market capitalisation, supplied by the caller (see internal/marketcap).
	// Assets missing from the map get tier "unknown" and are only dropped when
	// a market-cap filter is actually set.
	MarketCaps   map[string]marketcap.Info
	MinMarketCap float64          // 0 = no floor
	MaxMarketCap float64          // 0 = no ceiling
	Tiers        []marketcap.Tier // keep only these tiers (empty = all)

	// Listing age. Dates are resolved from each pair's first candle and
	// cached, since they never change.
	Listings     ListingCache    // optional; enables the LISTED column
	AgeClasses   []listing.Class // keep only these age buckets (empty = all)
	ListedAfter  time.Time       // keep pairs listed on or after this date
	ListedBefore time.Time       // keep pairs listed before this date

	// Data.
	Intervals  []string
	KlineLimit int
	ClosedOnly bool // ignore the candle that is still forming

	// Indicators.
	RSIPeriod  int
	MFIPeriod  int
	Smoothing  indicator.Smoothing
	Thresholds Thresholds

	// Scan behaviour.
	Workers    int
	MinConfirm int       // minimum number of intervals that must fire
	Side       Direction // "" = both
	Sort       SortMode  // how matches are ordered

	// Cache, if set, persists candles between runs. It is advisory: any error
	// it returns falls back to a plain Binance call.
	Cache KlineCache
	// OnCacheError, if set, receives cache failures so they are not silent.
	OnCacheError func(error)

	// Progress, if set, is called from a single goroutine after each symbol.
	Progress func(done, total int, symbol string)
}

// KlineCache stores candles between scans. Implemented by internal/store.
type KlineCache interface {
	LoadKlines(ctx context.Context, symbol, interval string, limit int) ([]binance.Kline, error)
	SaveKlines(ctx context.Context, symbol, interval string, klines []binance.Kline) error
}

// ListingCache stores listing dates permanently. Implemented by internal/store.
type ListingCache interface {
	LoadListings(ctx context.Context) (map[string]time.Time, error)
	SaveListings(ctx context.Context, listed map[string]time.Time) error
}

// Market is a tradable pair plus its 24h stats.
type Market struct {
	Symbol      string            `json:"symbol"`
	Base        string            `json:"base"`
	Quote       string            `json:"quote"`
	Category    category.Category `json:"category"`
	Price       float64           `json:"price"`
	ChangePct   float64           `json:"change_pct_24h"`
	QuoteVolume float64           `json:"quote_volume_24h"`

	// MarketCap is 0 and Tier is "unknown" when no data was found for the
	// base asset, which is normal for tokenised equities and obscure alts.
	MarketCap     float64        `json:"market_cap"`
	MarketCapRank int            `json:"market_cap_rank,omitempty"`
	Tier          marketcap.Tier `json:"tier"`

	// ListedAt is the open time of the pair's first candle; zero when listing
	// dates were not resolved for this run.
	ListedAt time.Time     `json:"listed_at,omitempty"`
	Age      listing.Class `json:"age"`
}

// IntervalResult holds the indicator readings for one interval.
type IntervalResult struct {
	Interval  string    `json:"interval"`
	Close     float64   `json:"close"`
	CloseTime time.Time `json:"close_time"`
	RSI       float64   `json:"rsi"`
	MFI       float64   `json:"mfi"`
	Signal    Signal    `json:"signal"`
	Err       string    `json:"error,omitempty"`
	// Insufficient separates "this pair is too newly listed to have enough
	// candles on this interval" from an actual fetch failure.
	Insufficient bool `json:"insufficient,omitempty"`
}

// Result is everything the scan found about one pair.
type Result struct {
	Market
	Intervals     []IntervalResult `json:"intervals"`
	Bias          Direction        `json:"bias"`
	Confirmations int              `json:"confirmations"` // intervals agreeing with Bias
	Score         int              `json:"score"`         // summed strength of those intervals
}

// TriggeredIntervals lists the intervals that agree with the result's bias.
func (r Result) TriggeredIntervals() []string {
	var out []string
	for _, iv := range r.Intervals {
		if iv.Signal.Direction == r.Bias {
			out = append(out, iv.Interval)
		}
	}
	return out
}

// Scanner runs scans against a Binance client.
type Scanner struct {
	client *binance.Client
	cfg    Config
}

// New validates cfg and returns a Scanner.
func New(client *binance.Client, cfg Config) (*Scanner, error) {
	if client == nil {
		return nil, errors.New("scanner: nil client")
	}
	if len(cfg.Intervals) == 0 {
		return nil, errors.New("scanner: no intervals given")
	}
	if cfg.RSIPeriod < 2 || cfg.MFIPeriod < 2 {
		return nil, errors.New("scanner: indicator periods must be >= 2")
	}
	if err := cfg.Thresholds.Validate(); err != nil {
		return nil, err
	}
	// Wilder smoothing needs a long warm-up before it stabilises; ask for
	// clearly more candles than the raw period.
	need := maxInt(cfg.RSIPeriod, cfg.MFIPeriod) + 2
	if cfg.ClosedOnly {
		need++
	}
	if cfg.KlineLimit < need {
		return nil, fmt.Errorf("scanner: klines (%d) must be at least %d for the configured periods", cfg.KlineLimit, need)
	}
	if cfg.Workers < 1 {
		cfg.Workers = 1
	}
	if cfg.Quote == "" {
		cfg.Quote = "USDT"
	}
	return &Scanner{client: client, cfg: cfg}, nil
}

var leveragedSuffixes = []string{"UPUSDT", "DOWNUSDT", "BULLUSDT", "BEARUSDT"}

// Markets resolves the list of pairs to scan.
func (s *Scanner) Markets(ctx context.Context) ([]Market, error) {
	info, err := s.client.ExchangeInfo(ctx)
	if err != nil {
		return nil, fmt.Errorf("exchangeInfo: %w", err)
	}
	tickers, err := s.client.Tickers24h(ctx)
	if err != nil {
		return nil, fmt.Errorf("ticker/24hr: %w", err)
	}

	stats := make(map[string]binance.Ticker24h, len(tickers))
	for _, t := range tickers {
		stats[t.Symbol] = t
	}
	bySymbol := make(map[string]binance.SymbolInfo, len(info))
	for _, si := range info {
		bySymbol[si.Symbol] = si
	}

	// Explicit symbol list: honour it as given, only checking it exists.
	if len(s.cfg.Symbols) > 0 {
		out := make([]Market, 0, len(s.cfg.Symbols))
		for _, raw := range s.cfg.Symbols {
			sym := strings.ToUpper(strings.TrimSpace(raw))
			if sym == "" {
				continue
			}
			si, ok := bySymbol[sym]
			if !ok {
				return nil, fmt.Errorf("unknown symbol %q on this exchange", sym)
			}
			out = append(out, s.marketOf(si, stats[sym]))
		}
		if len(out) == 0 {
			return nil, errors.New("no valid symbols given")
		}
		return out, nil
	}

	quote := strings.ToUpper(s.cfg.Quote)
	var out []Market
	for _, si := range info {
		if si.QuoteAsset != quote || si.Status != "TRADING" || !si.IsSpotTradingAllowed {
			continue
		}
		cat := category.Of(si.BaseAsset)
		if s.cfg.ExcludeStable && cat == category.Stablecoin {
			continue
		}
		if s.cfg.ExcludeLeveraged && isLeveraged(si.Symbol) {
			continue
		}
		if !s.wantedCategory(cat) {
			continue
		}
		t, ok := stats[si.Symbol]
		if !ok || t.QuoteVolume < s.cfg.MinQuoteVolume {
			continue
		}
		m := s.marketOf(si, t)
		if !s.wantedMarketCap(m) {
			continue
		}
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no %s pair passed the filters (min-volume=%.0f)", quote, s.cfg.MinQuoteVolume)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].QuoteVolume > out[j].QuoteVolume })
	if s.cfg.TopN > 0 && len(out) > s.cfg.TopN {
		out = out[:s.cfg.TopN]
	}

	// Listing dates come last: they cost a request per pair, so resolve them
	// only for the pairs that survived every cheaper filter.
	if s.needsListings() {
		return s.applyListings(ctx, out)
	}
	for i := range out {
		out[i].Age = listing.UnknownAge
	}
	return out, nil
}

func (s *Scanner) marketOf(si binance.SymbolInfo, t binance.Ticker24h) Market {
	m := Market{
		Symbol:      si.Symbol,
		Base:        si.BaseAsset,
		Quote:       si.QuoteAsset,
		Category:    category.Of(si.BaseAsset),
		Price:       t.LastPrice,
		ChangePct:   t.PriceChangePercent,
		QuoteVolume: t.QuoteVolume,
		Tier:        marketcap.Unknown,
		Age:         listing.UnknownAge,
	}
	if info, ok := s.cfg.MarketCaps[strings.ToUpper(si.BaseAsset)]; ok {
		m.MarketCap = info.MarketCap
		m.MarketCapRank = info.Rank
		m.Tier = marketcap.TierOf(info.MarketCap)
	}
	return m
}

// needsListings reports whether this run has to resolve listing dates. They
// cost one request per pair the first time, so they are only fetched when a
// cache makes that a one-off, or when the run actually filters on them.
func (s *Scanner) needsListings() bool {
	return s.cfg.Listings != nil ||
		len(s.cfg.AgeClasses) > 0 ||
		!s.cfg.ListedAfter.IsZero() ||
		!s.cfg.ListedBefore.IsZero() ||
		s.cfg.Sort == SortListed
}

// applyListings fills in ListedAt and Age, then drops the pairs the age
// filters exclude.
func (s *Scanner) applyListings(ctx context.Context, markets []Market) ([]Market, error) {
	dates, err := s.resolveListings(ctx, markets)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	out := markets[:0]
	for _, m := range markets {
		if at, ok := dates[m.Symbol]; ok {
			m.ListedAt = at
		}
		m.Age = listing.ClassOf(m.ListedAt, now)
		if s.wantedAge(m) {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no pair passed the listing age filters")
	}
	return out, nil
}

func (s *Scanner) wantedAge(m Market) bool {
	// A pair with no resolved date cannot satisfy a date boundary.
	if !s.cfg.ListedAfter.IsZero() && (m.ListedAt.IsZero() || m.ListedAt.Before(s.cfg.ListedAfter)) {
		return false
	}
	if !s.cfg.ListedBefore.IsZero() && (m.ListedAt.IsZero() || !m.ListedAt.Before(s.cfg.ListedBefore)) {
		return false
	}
	if len(s.cfg.AgeClasses) == 0 {
		return true
	}
	for _, want := range s.cfg.AgeClasses {
		if want == m.Age {
			return true
		}
	}
	return false
}

// resolveListings returns the listing date of every market, reading the cache
// first and asking Binance only for the ones missing from it.
func (s *Scanner) resolveListings(ctx context.Context, markets []Market) (map[string]time.Time, error) {
	known := map[string]time.Time{}
	if s.cfg.Listings != nil {
		cached, err := s.cfg.Listings.LoadListings(ctx)
		if err != nil {
			s.cacheError(err)
		} else {
			known = cached
		}
	}

	var missing []string
	for _, m := range markets {
		if _, ok := known[m.Symbol]; !ok {
			missing = append(missing, m.Symbol)
		}
	}
	if len(missing) == 0 {
		return known, nil
	}

	fetched, err := s.fetchListings(ctx, missing)
	if err != nil {
		return nil, err
	}
	if len(fetched) > 0 && s.cfg.Listings != nil {
		if err := s.cfg.Listings.SaveListings(ctx, fetched); err != nil {
			s.cacheError(err)
		}
	}
	for symbol, at := range fetched {
		known[symbol] = at
	}
	return known, nil
}

// fetchListings asks for the single oldest daily candle of each symbol; its
// open time is the listing date.
func (s *Scanner) fetchListings(ctx context.Context, symbols []string) (map[string]time.Time, error) {
	type found struct {
		symbol string
		at     time.Time
	}

	jobs := make(chan string)
	results := make(chan found)

	var wg sync.WaitGroup
	for i := 0; i < s.cfg.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for symbol := range jobs {
				// A startTime of 1ms past the epoch asks Binance to start at
				// the beginning of time, so the single candle it returns is
				// the oldest that exists. (0 would mean "most recent".)
				klines, err := s.client.KlinesFrom(ctx, symbol, "1d", 1, 1)
				at := time.Time{}
				if err == nil && len(klines) > 0 {
					at = klines[0].OpenTime.UTC()
				}
				select {
				case results <- found{symbol: symbol, at: at}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	go func() {
		defer close(jobs)
		for _, symbol := range symbols {
			select {
			case jobs <- symbol:
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		wg.Wait()
		close(results)
	}()

	out := make(map[string]time.Time, len(symbols))
	done := 0
	for r := range results {
		done++
		if s.cfg.Progress != nil {
			s.cfg.Progress(done, len(symbols), "listing "+r.symbol)
		}
		// A symbol whose date could not be read is left out rather than
		// cached as zero, so a later run retries it.
		if !r.at.IsZero() {
			out[r.symbol] = r.at
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// wantedMarketCap applies the market-cap filters. Pairs with no data pass
// unless a filter is actually configured, so the columns stay informative
// without silently dropping half the market.
func (s *Scanner) wantedMarketCap(m Market) bool {
	if s.cfg.MinMarketCap > 0 && m.MarketCap < s.cfg.MinMarketCap {
		return false
	}
	if s.cfg.MaxMarketCap > 0 && (m.MarketCap <= 0 || m.MarketCap > s.cfg.MaxMarketCap) {
		return false
	}
	if len(s.cfg.Tiers) == 0 {
		return true
	}
	for _, want := range s.cfg.Tiers {
		if want == m.Tier {
			return true
		}
	}
	return false
}

// wantedCategory reports whether cat passes the configured filter. An empty
// filter accepts everything.
func (s *Scanner) wantedCategory(cat category.Category) bool {
	if len(s.cfg.Categories) == 0 {
		return true
	}
	for _, want := range s.cfg.Categories {
		if want == cat {
			return true
		}
	}
	return false
}

func isLeveraged(symbol string) bool {
	for _, suffix := range leveragedSuffixes {
		if strings.HasSuffix(symbol, suffix) {
			return true
		}
	}
	return false
}

// Scan analyses every market and returns the ones that match the filters,
// best setup first. Per-symbol network failures are reported inside the
// result instead of aborting the whole scan.
func (s *Scanner) Scan(ctx context.Context, markets []Market) ([]Result, error) {
	jobs := make(chan Market)
	results := make(chan Result)

	var wg sync.WaitGroup
	for i := 0; i < s.cfg.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for m := range jobs {
				select {
				case results <- s.analyse(ctx, m):
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	go func() {
		defer close(jobs)
		for _, m := range markets {
			select {
			case jobs <- m:
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		wg.Wait()
		close(results)
	}()

	all := make([]Result, 0, len(markets))
	done := 0
	for r := range results {
		done++
		if s.cfg.Progress != nil {
			s.cfg.Progress(done, len(markets), r.Symbol)
		}
		all = append(all, r)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	matched := make([]Result, 0, len(all))
	for _, r := range all {
		// MinConfirm == 0 keeps every pair, including the neutral ones.
		if r.Confirmations < s.cfg.MinConfirm {
			continue
		}
		if s.cfg.Side != "" && r.Bias != s.cfg.Side {
			continue
		}
		matched = append(matched, r)
	}

	sort.SliceStable(matched, lessFunc(matched, s.cfg.Sort))
	return matched, nil
}

// SortMode picks how matched pairs are ordered.
type SortMode string

const (
	// SortSignal ranks by how many timeframes agree, then by sector: a
	// platform coin outranks a memecoin with the same number of hits.
	SortSignal SortMode = "signal"
	// SortCategory puts every platform coin above everything else, however
	// strong the other setups look.
	SortCategory SortMode = "category"
	// SortMarketCap ranks by market cap, biggest first.
	SortMarketCap SortMode = "mcap"
	// SortListed ranks by listing date, newest first.
	SortListed SortMode = "listed"
)

// ParseSortMode converts a CLI or query value into a SortMode.
func ParseSortMode(s string) (SortMode, error) {
	switch SortMode(strings.ToLower(strings.TrimSpace(s))) {
	case SortSignal, "":
		return SortSignal, nil
	case SortCategory:
		return SortCategory, nil
	case SortMarketCap:
		return SortMarketCap, nil
	case SortListed:
		return SortListed, nil
	default:
		return "", fmt.Errorf("unknown sort %q (want signal, category, mcap or listed)", s)
	}
}

func lessFunc(rs []Result, mode SortMode) func(i, j int) bool {
	return func(i, j int) bool {
		a, b := rs[i], rs[j]
		if mode == SortCategory && a.Category != b.Category {
			return a.Category.Rank() < b.Category.Rank()
		}
		if mode == SortMarketCap && a.MarketCap != b.MarketCap {
			return a.MarketCap > b.MarketCap
		}
		if mode == SortListed && !a.ListedAt.Equal(b.ListedAt) {
			// Newest listing first; pairs with no date sink to the bottom.
			if a.ListedAt.IsZero() || b.ListedAt.IsZero() {
				return !a.ListedAt.IsZero()
			}
			return a.ListedAt.After(b.ListedAt)
		}
		if a.Confirmations != b.Confirmations {
			return a.Confirmations > b.Confirmations
		}
		if ra, rb := a.Category.Rank(), b.Category.Rank(); ra != rb {
			return ra < rb
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.QuoteVolume > b.QuoteVolume
	}
}

func (s *Scanner) analyse(ctx context.Context, m Market) Result {
	res := Result{Market: m, Bias: Neutral}

	for _, interval := range s.cfg.Intervals {
		ir := IntervalResult{Interval: interval, Signal: Signal{Direction: Neutral, Label: "-"}}

		klines, err := s.klines(ctx, m.Symbol, interval)
		if err != nil {
			ir.Err = err.Error()
			res.Intervals = append(res.Intervals, ir)
			continue
		}
		if s.cfg.ClosedOnly && len(klines) > 0 && !klines[len(klines)-1].Closed(time.Now()) {
			klines = klines[:len(klines)-1]
		}

		highs, lows, closes, volumes := split(klines)
		rsiSeries, err := indicator.RSI(closes, s.cfg.RSIPeriod, s.cfg.Smoothing)
		if err != nil {
			ir.Err = err.Error()
			ir.Insufficient = errors.Is(err, indicator.ErrNotEnoughData)
			res.Intervals = append(res.Intervals, ir)
			continue
		}
		mfiSeries, err := indicator.MFI(highs, lows, closes, volumes, s.cfg.MFIPeriod)
		if err != nil {
			ir.Err = err.Error()
			ir.Insufficient = errors.Is(err, indicator.ErrNotEnoughData)
			res.Intervals = append(res.Intervals, ir)
			continue
		}

		rsi, okR := indicator.Last(rsiSeries)
		mfi, okM := indicator.Last(mfiSeries)
		if !okR || !okM {
			ir.Err = "indicator produced no value"
			res.Intervals = append(res.Intervals, ir)
			continue
		}

		last := klines[len(klines)-1]
		ir.RSI, ir.MFI = rsi, mfi
		ir.Close, ir.CloseTime = last.Close, last.CloseTime
		ir.Signal = Evaluate(rsi, mfi, s.cfg.Thresholds)
		res.Intervals = append(res.Intervals, ir)
	}

	var longCount, shortCount, longScore, shortScore int
	for _, iv := range res.Intervals {
		switch iv.Signal.Direction {
		case Long:
			longCount++
			longScore += iv.Signal.Strength
		case Short:
			shortCount++
			shortScore += iv.Signal.Strength
		}
	}
	switch {
	case longCount > shortCount:
		res.Bias, res.Confirmations, res.Score = Long, longCount, longScore
	case shortCount > longCount:
		res.Bias, res.Confirmations, res.Score = Short, shortCount, shortScore
	default:
		// Either nothing fired, or the timeframes contradict each other.
		res.Bias, res.Confirmations, res.Score = Neutral, 0, 0
	}
	return res
}

// klines returns the candles to run the indicators on, using the cache when
// one is configured.
//
// The cache only pays off when it lets us skip the request entirely, because
// the scan is limited by the request rate, not by bandwidth. That happens when
// we already hold the candle currently forming: every earlier candle is then
// closed and final, which is exactly what ClosedOnly mode needs. Otherwise we
// still ask Binance, but only from the newest candle we have onwards.
func (s *Scanner) klines(ctx context.Context, symbol, interval string) ([]binance.Kline, error) {
	limit := s.cfg.KlineLimit
	if s.cfg.Cache == nil {
		return s.client.Klines(ctx, symbol, interval, limit)
	}

	cached, err := s.cfg.Cache.LoadKlines(ctx, symbol, interval, limit)
	if err != nil {
		s.cacheError(err)
		cached = nil
	}

	if s.cfg.ClosedOnly && len(cached) >= limit && holdsCurrentCandle(cached, interval, time.Now()) {
		return cached, nil
	}

	var startMs int64
	if len(cached) > 0 {
		// Re-request the newest candle we hold: it may have been stored while
		// it was still forming.
		startMs = cached[len(cached)-1].OpenTime.UnixMilli()
	}

	fresh, err := s.client.KlinesFrom(ctx, symbol, interval, startMs, limit)
	if err != nil {
		// Stale candles still beat no reading at all.
		if len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}

	if err := s.cfg.Cache.SaveKlines(ctx, symbol, interval, fresh); err != nil {
		s.cacheError(err)
	}
	return mergeKlines(cached, fresh, limit), nil
}

func (s *Scanner) cacheError(err error) {
	if s.cfg.OnCacheError != nil {
		s.cfg.OnCacheError(err)
	}
}

// holdsCurrentCandle reports whether klines already contains the candle that
// is forming right now, which means every closed candle is present too.
func holdsCurrentCandle(klines []binance.Kline, interval string, now time.Time) bool {
	if len(klines) == 0 {
		return false
	}
	start, ok := binance.PeriodStart(interval, now)
	if !ok {
		return false // variable-length interval: never trust the cache alone
	}
	return !klines[len(klines)-1].OpenTime.Before(start)
}

// mergeKlines overlays fresh onto cached by open time and keeps the newest
// limit candles, oldest first.
func mergeKlines(cached, fresh []binance.Kline, limit int) []binance.Kline {
	if len(cached) == 0 {
		return tail(fresh, limit)
	}
	byOpen := make(map[int64]binance.Kline, len(cached)+len(fresh))
	order := make([]int64, 0, len(cached)+len(fresh))
	for _, k := range cached {
		ms := k.OpenTime.UnixMilli()
		if _, seen := byOpen[ms]; !seen {
			order = append(order, ms)
		}
		byOpen[ms] = k
	}
	for _, k := range fresh {
		ms := k.OpenTime.UnixMilli()
		if _, seen := byOpen[ms]; !seen {
			order = append(order, ms)
		}
		byOpen[ms] = k // fresh always wins
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })

	out := make([]binance.Kline, 0, len(order))
	for _, ms := range order {
		out = append(out, byOpen[ms])
	}
	return tail(out, limit)
}

func tail(klines []binance.Kline, limit int) []binance.Kline {
	if limit > 0 && len(klines) > limit {
		return klines[len(klines)-limit:]
	}
	return klines
}

func split(klines []binance.Kline) (highs, lows, closes, volumes []float64) {
	n := len(klines)
	highs = make([]float64, n)
	lows = make([]float64, n)
	closes = make([]float64, n)
	volumes = make([]float64, n)
	for i, k := range klines {
		highs[i], lows[i], closes[i], volumes[i] = k.High, k.Low, k.Close, k.Volume
	}
	return
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
