// Command web serves a browser dashboard on top of the same scanner engine the
// CLI uses. The page calls /api/scan, which returns exactly the JSON payload
// that `scanner -format json` writes.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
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

//go:embed static
var embedded embed.FS

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	baseURL := flag.String("base-url", binance.DefaultBaseURL, "Binance REST host")
	rps := flag.Float64("rps", 25, "max Binance requests per second")
	workers := flag.Int("workers", 8, "concurrent symbol workers")
	klines := flag.Int("klines", 200, "candles fetched per interval")
	cacheTTL := flag.Duration("cache", 2*time.Minute, "how long an identical scan is reused")
	timeout := flag.Duration("timeout", 5*time.Minute, "timeout for a single scan")
	mysqlDSN := flag.String("mysql", os.Getenv("MYSQL_DSN"), "MySQL DSN for the candle cache and scan history (empty = disabled)")
	keepRuns := flag.Int("keep-runs", 200, "how many past scans to keep in MySQL")
	mcapPages := flag.Int("mcap-pages", 8, "CoinGecko pages of 250 coins to fetch when refreshing market caps")
	mcapTTL := flag.Duration("mcap-ttl", 12*time.Hour, "how long market caps stay fresh (0 = never fetch)")
	coingeckoKey := flag.String("coingecko-key", os.Getenv("COINGECKO_API_KEY"), "CoinGecko demo API key, which lifts the free rate limit")
	flag.Parse()

	static, err := fs.Sub(embedded, "static")
	if err != nil {
		log.Fatal(err)
	}

	srv := &server{
		client:   binance.New(binance.WithBaseURL(*baseURL), binance.WithRequestsPerSecond(*rps)),
		workers:  *workers,
		klines:   *klines,
		timeout:  *timeout,
		cacheTTL: *cacheTTL,
		cache:    map[string]cacheEntry{},
		static:   http.FileServer(http.FS(static)),
		keepRuns: *keepRuns,

		mcapClient: marketcap.New(marketcap.WithAPIKey(*coingeckoKey)),
		mcapPages:  *mcapPages,
		mcapTTL:    *mcapTTL,
	}

	if *mysqlDSN != "" {
		db, err := store.Open(context.Background(), *mysqlDSN)
		if err != nil {
			log.Fatalf("mysql: %v", err)
		}
		defer db.Close()
		srv.store = db

		if st, err := db.Stats(context.Background()); err == nil {
			log.Printf("mysql cache: %d candles for %d pairs, %d past scans", st.Klines, st.Pairs, st.Runs)
		}
	} else {
		log.Print("mysql not configured: candles are fetched fresh on every scan")
	}

	// CoinGecko's free tier takes minutes for the full list, so market caps are
	// refreshed in the background: scans run immediately, with whatever data is
	// already available.
	if *mcapTTL > 0 {
		go srv.refreshMarketCapsLoop(context.Background())
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/scan", srv.handleScan)
	mux.HandleFunc("/api/last", srv.handleLast)
	mux.HandleFunc("/api/progress", srv.handleProgress)
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"status":"ok"}`)
	})
	mux.Handle("/", srv.static)

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           logging(mux),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      *timeout + 30*time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("dashboard on http://localhost%s", normaliseAddr(*addr))
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
}

type server struct {
	client   *binance.Client
	workers  int
	klines   int
	timeout  time.Duration
	static   http.Handler
	store    *store.DB // nil when MySQL is not configured
	keepRuns int

	// A scan hits Binance a few hundred times, so only one runs at a time and
	// an identical request within cacheTTL is served from memory.
	scanMu   sync.Mutex
	cacheMu  sync.RWMutex
	cache    map[string]cacheEntry
	cacheTTL time.Duration

	// progress is polled by the page while a scan is in flight; scanning the
	// whole market takes well over a minute, so a spinner alone is not enough.
	progMu sync.RWMutex
	prog   progress

	mcapClient *marketcap.Client
	mcapPages  int
	mcapTTL    time.Duration
	mcapMu     sync.RWMutex
	mcaps      map[string]marketcap.Info
	mcapsAt    time.Time
}

// listingStore exposes the store as an interface, or nil when MySQL is not
// configured. Assigning a nil *store.DB straight to the interface field would
// yield a non-nil interface wrapping a nil pointer, and the scanner would then
// try to use it.
func (s *server) listingStore() scanner.ListingCache {
	if s.store == nil {
		return nil
	}
	return s.store
}

// marketCaps returns the current snapshot, safe to read concurrently.
func (s *server) marketCaps() map[string]marketcap.Info {
	s.mcapMu.RLock()
	defer s.mcapMu.RUnlock()
	return s.mcaps
}

// refreshMarketCapsLoop seeds the snapshot from MySQL, then keeps it fresh.
func (s *server) refreshMarketCapsLoop(ctx context.Context) {
	if s.store != nil {
		if caps, at, err := s.store.LoadMarketCaps(ctx); err != nil {
			log.Printf("market caps: %v", err)
		} else if len(caps) > 0 {
			s.setMarketCaps(caps, at)
			log.Printf("market caps: %d assets loaded from mysql (%s old)",
				len(caps), time.Since(at).Round(time.Minute))
		}
	}

	for {
		s.mcapMu.RLock()
		age := time.Since(s.mcapsAt)
		have := len(s.mcaps)
		s.mcapMu.RUnlock()

		if have == 0 || age >= s.mcapTTL {
			s.refreshMarketCaps(ctx)
		}

		// Re-check well before the TTL expires so the snapshot never goes stale
		// while nobody is looking.
		wait := s.mcapTTL / 4
		if wait < time.Minute {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (s *server) refreshMarketCaps(ctx context.Context) {
	log.Printf("market caps: refreshing %d pages from CoinGecko", s.mcapPages)
	caps, err := s.mcapClient.Fetch(ctx, s.mcapPages, nil)
	if err != nil {
		log.Printf("market caps: refresh failed: %v", err)
		return
	}
	s.setMarketCaps(caps, time.Now())
	log.Printf("market caps: %d assets refreshed", len(caps))

	if s.store != nil {
		if err := s.store.SaveMarketCaps(ctx, caps); err != nil {
			log.Printf("market caps: not cached: %v", err)
		}
	}
}

func (s *server) setMarketCaps(caps map[string]marketcap.Info, at time.Time) {
	s.mcapMu.Lock()
	defer s.mcapMu.Unlock()
	s.mcaps = caps
	s.mcapsAt = at
}

type cacheEntry struct {
	body []byte
	at   time.Time
}

type progress struct {
	Running bool      `json:"running"`
	Phase   string    `json:"phase"` // "markets" | "scan"
	Done    int       `json:"done"`
	Total   int       `json:"total"`
	Started time.Time `json:"-"`
}

func (s *server) setPhase(phase string, done, total int) {
	s.progMu.Lock()
	defer s.progMu.Unlock()
	if !s.prog.Running {
		s.prog.Started = time.Now()
	}
	s.prog.Running = true
	s.prog.Phase = phase
	s.prog.Done = done
	s.prog.Total = total
}

func (s *server) endProgress() {
	s.progMu.Lock()
	defer s.progMu.Unlock()
	s.prog = progress{}
}

func (s *server) handleProgress(w http.ResponseWriter, r *http.Request) {
	s.progMu.RLock()
	p := s.prog
	s.progMu.RUnlock()

	out := struct {
		progress
		ElapsedMS int64 `json:"elapsed_ms"`
	}{progress: p}
	if p.Running {
		out.ElapsedMS = time.Since(p.Started).Milliseconds()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *server) handleScan(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.configFrom(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	key := r.URL.Query().Encode()
	if body, at, ok := s.cached(key); ok {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Cache", "hit")
		w.Header().Set("X-Cache-Age", strconv.Itoa(int(time.Since(at).Seconds())))
		_, _ = w.Write(body)
		return
	}

	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	// Another request may have filled the cache while we waited for the lock.
	if body, at, ok := s.cached(key); ok {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Cache", "hit")
		w.Header().Set("X-Cache-Age", strconv.Itoa(int(time.Since(at).Seconds())))
		_, _ = w.Write(body)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()

	s.setPhase("markets", 0, 0)
	defer s.endProgress()
	cfg.Progress = func(done, total int, _ string) { s.setPhase("scan", done, total) }
	if s.store != nil {
		cfg.Cache = s.store
		cfg.OnCacheError = logCacheErrorOnce()
	}

	sc, err := scanner.New(s.client, cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	started := time.Now()
	markets, err := sc.Markets(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	s.setPhase("scan", 0, len(markets))

	results, err := sc.Scan(ctx, markets)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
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

	var buf strings.Builder
	if err := report.Render(&buf, report.JSON, results, meta); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	body := []byte(buf.String())
	s.remember(key, body)
	s.persistRun(key, meta, len(results), body)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Cache", "miss")
	_, _ = w.Write(body)
}

// persistRun records a finished scan so /api/last can paint the page instantly
// on the next visit. A storage failure must not fail the request the user is
// waiting on, so it is only logged.
func (s *server) persistRun(key string, meta report.Meta, matched int, payload []byte) {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	run := store.Run{
		ParamsKey: key,
		StartedAt: meta.StartedAt,
		ElapsedMS: meta.Elapsed.Milliseconds(),
		Intervals: strings.Join(meta.Intervals, ","),
		Scanned:   meta.Scanned,
		Matched:   matched,
		Payload:   payload,
	}
	if err := s.store.SaveRun(ctx, run); err != nil {
		log.Printf("save run: %v", err)
		return
	}
	if err := s.store.PruneRuns(ctx, s.keepRuns); err != nil {
		log.Printf("prune runs: %v", err)
	}
}

// handleLast serves the most recent stored scan without touching Binance, so
// the page has something to show while a fresh scan runs.
func (s *server) handleLast(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintln(w, `{"error":"no history: MySQL is not configured"}`)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	run, err := s.store.LatestRun(ctx, r.URL.Query().Get("params"), 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if run == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintln(w, `{"error":"no scan stored yet"}`)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Cache", "mysql")
	w.Header().Set("X-Scan-Age", strconv.Itoa(int(time.Since(run.StartedAt).Seconds())))
	_, _ = w.Write(run.Payload)
}

func logCacheErrorOnce() func(error) {
	var once sync.Once
	return func(err error) {
		once.Do(func() { log.Printf("candle cache disabled for this scan: %v", err) })
	}
}

func (s *server) cached(key string) ([]byte, time.Time, bool) {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	e, ok := s.cache[key]
	if !ok || time.Since(e.at) > s.cacheTTL {
		return nil, time.Time{}, false
	}
	return e.body, e.at, true
}

func (s *server) remember(key string, body []byte) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	// Drop expired entries so the map cannot grow without bound.
	for k, e := range s.cache {
		if time.Since(e.at) > s.cacheTTL {
			delete(s.cache, k)
		}
	}
	s.cache[key] = cacheEntry{body: body, at: time.Now()}
}

// configFrom builds a scan config from query parameters, falling back to the
// same defaults as the CLI.
func (s *server) configFrom(q map[string][]string) (scanner.Config, error) {
	get := func(name string) string {
		if v, ok := q[name]; ok && len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}

	cfg := scanner.Config{
		Quote:            "USDT",
		MinQuoteVolume:   0, // scan every pair unless the page asks for a filter
		ExcludeStable:    true,
		ExcludeLeveraged: true,
		Intervals:        []string{"15m", "1h", "4h", "1d"},
		KlineLimit:       s.klines,
		ClosedOnly:       true,
		RSIPeriod:        14,
		MFIPeriod:        14,
		Smoothing:        indicator.Wilder,
		Thresholds:       scanner.DefaultThresholds(),
		Workers:          s.workers,
		MinConfirm:       1,
		MarketCaps:       s.marketCaps(),
		Listings:         s.listingStore(),
	}

	if v := get("quote"); v != "" {
		cfg.Quote = strings.ToUpper(v)
	}
	if v := get("symbols"); v != "" {
		cfg.Symbols = splitList(v)
	}
	if v := get("intervals"); v != "" {
		cfg.Intervals = splitList(v)
		for _, iv := range cfg.Intervals {
			if !validIntervals[iv] {
				return cfg, fmt.Errorf("invalid interval %q", iv)
			}
		}
	}
	if len(cfg.Intervals) == 0 {
		return cfg, errors.New("at least one interval is required")
	}

	type numField struct {
		name string
		set  func(float64)
	}
	for _, f := range []numField{
		{"min_volume", func(v float64) { cfg.MinQuoteVolume = v }},
		{"min_mcap", func(v float64) { cfg.MinMarketCap = v }},
		{"max_mcap", func(v float64) { cfg.MaxMarketCap = v }},
		{"top", func(v float64) { cfg.TopN = int(v) }},
		{"min_confirm", func(v float64) { cfg.MinConfirm = int(v) }},
		{"rsi_period", func(v float64) { cfg.RSIPeriod = int(v) }},
		{"mfi_period", func(v float64) { cfg.MFIPeriod = int(v) }},
		{"rsi_low", func(v float64) { cfg.Thresholds.RSILow = v }},
		{"rsi_high", func(v float64) { cfg.Thresholds.RSIHigh = v }},
		{"mfi_low", func(v float64) { cfg.Thresholds.MFILow = v }},
		{"mfi_high", func(v float64) { cfg.Thresholds.MFIHigh = v }},
	} {
		raw := get(f.name)
		if raw == "" {
			continue
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return cfg, fmt.Errorf("%s: %q is not a number", f.name, raw)
		}
		f.set(v)
	}

	if v := get("side"); v != "" {
		side, err := scanner.ParseDirection(v)
		if err != nil {
			return cfg, err
		}
		cfg.Side = side
	}
	if v := get("category"); v != "" {
		cats, err := category.ParseList(v)
		if err != nil {
			return cfg, err
		}
		cfg.Categories = cats
	}
	if v := get("tier"); v != "" {
		tiers, err := marketcap.ParseTierList(v)
		if err != nil {
			return cfg, err
		}
		cfg.Tiers = tiers
	}
	if v := get("age"); v != "" {
		ages, err := listing.ParseList(v)
		if err != nil {
			return cfg, err
		}
		cfg.AgeClasses = ages
	}
	for _, f := range []struct {
		name string
		set  func(time.Time)
	}{
		{"listed_after", func(t time.Time) { cfg.ListedAfter = t }},
		{"listed_before", func(t time.Time) { cfg.ListedBefore = t }},
	} {
		raw := get(f.name)
		if raw == "" {
			continue
		}
		t, err := listing.ParseDate(raw)
		if err != nil {
			return cfg, err
		}
		f.set(t)
	}
	if v := get("sort"); v != "" {
		mode, err := scanner.ParseSortMode(v)
		if err != nil {
			return cfg, err
		}
		cfg.Sort = mode
	}
	if v := get("smoothing"); v != "" {
		sm, err := indicator.ParseSmoothing(v)
		if err != nil {
			return cfg, err
		}
		cfg.Smoothing = sm
	}
	if v := get("closed_only"); v != "" {
		cfg.ClosedOnly = v == "1" || v == "true"
	}
	if v := get("include_stable"); v != "" {
		cfg.ExcludeStable = !(v == "1" || v == "true")
	}
	return cfg, nil
}

func writeError(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	body := struct {
		Error string `json:"error"`
	}{err.Error()}
	_ = json.NewEncoder(w).Encode(body)
}

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("%s %s %s", r.Method, r.URL.RequestURI(), time.Since(started).Round(time.Millisecond))
		}
	})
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

func normaliseAddr(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return addr
	}
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i:]
	}
	return ":" + addr
}

var validIntervals = map[string]bool{
	"1m": true, "3m": true, "5m": true, "15m": true, "30m": true,
	"1h": true, "2h": true, "4h": true, "6h": true, "8h": true, "12h": true,
	"1d": true, "3d": true, "1w": true,
}
