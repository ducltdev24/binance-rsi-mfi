// Package store persists candles and scan results in MySQL so a rescan can
// skip the Binance calls it already made. It is optional: every command works
// unchanged when no DSN is configured.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/ducltdev24/binance-rsi-mfi/internal/binance"
	"github.com/ducltdev24/binance-rsi-mfi/internal/marketcap"
)

// DB is a MySQL-backed cache.
type DB struct {
	db *sql.DB
}

// Open connects, verifies the connection and creates the schema if needed.
func Open(ctx context.Context, dsn string) (*DB, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(8)
	db.SetConnMaxLifetime(time.Hour)

	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}

	s := &DB{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the connection pool.
func (d *DB) Close() error { return d.db.Close() }

// `interval` is a reserved word in MySQL, hence interval_name.
var schema = []string{
	"CREATE TABLE IF NOT EXISTS klines (" +
		"symbol VARCHAR(32) NOT NULL," +
		"interval_name VARCHAR(8) NOT NULL," +
		"open_time BIGINT NOT NULL," +
		"close_time BIGINT NOT NULL," +
		"`open` DOUBLE NOT NULL," +
		"`high` DOUBLE NOT NULL," +
		"`low` DOUBLE NOT NULL," +
		"`close` DOUBLE NOT NULL," +
		"volume DOUBLE NOT NULL," +
		"quote_volume DOUBLE NOT NULL," +
		"trades BIGINT NOT NULL," +
		"updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP," +
		"PRIMARY KEY (symbol, interval_name, open_time)" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4",

	// A pair's first candle never moves, so these rows never need refreshing.
	"CREATE TABLE IF NOT EXISTS listings (" +
		"symbol VARCHAR(32) NOT NULL," +
		"listed_at BIGINT NOT NULL," +
		"resolved_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP," +
		"PRIMARY KEY (symbol)" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4",

	"CREATE TABLE IF NOT EXISTS market_caps (" +
		"asset VARCHAR(32) NOT NULL," +
		"coin_id VARCHAR(96) NOT NULL," +
		"name VARCHAR(128) NOT NULL," +
		"market_cap DOUBLE NOT NULL," +
		"cap_rank INT NOT NULL," +
		"fdv DOUBLE NOT NULL," +
		"circulating DOUBLE NOT NULL," +
		"updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP," +
		"PRIMARY KEY (asset)" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4",

	"CREATE TABLE IF NOT EXISTS scan_runs (" +
		"id BIGINT NOT NULL AUTO_INCREMENT," +
		"params_key VARCHAR(191) NOT NULL," +
		"started_at DATETIME(3) NOT NULL," +
		"elapsed_ms INT NOT NULL," +
		"intervals VARCHAR(128) NOT NULL," +
		"pairs_scanned INT NOT NULL," +
		"pairs_matched INT NOT NULL," +
		"payload JSON NOT NULL," +
		"PRIMARY KEY (id)," +
		"KEY idx_params_started (params_key, started_at)," +
		"KEY idx_started (started_at)" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4",
}

func (d *DB) migrate(ctx context.Context) error {
	for _, stmt := range schema {
		if _, err := d.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store: migrate: %w", err)
		}
	}
	return nil
}

const klineColumns = "open_time, `open`, `high`, `low`, `close`, volume, close_time, quote_volume, trades"

// LoadKlines returns up to limit of the most recent stored candles for
// symbol/interval, oldest first.
func (d *DB) LoadKlines(ctx context.Context, symbol, interval string, limit int) ([]binance.Kline, error) {
	if limit <= 0 {
		return nil, nil
	}
	const q = "SELECT " + klineColumns + " FROM klines " +
		"WHERE symbol = ? AND interval_name = ? ORDER BY open_time DESC LIMIT ?"

	rows, err := d.db.QueryContext(ctx, q, symbol, interval, limit)
	if err != nil {
		return nil, fmt.Errorf("store: load klines %s %s: %w", symbol, interval, err)
	}
	defer rows.Close()

	out := make([]binance.Kline, 0, limit)
	for rows.Next() {
		var k binance.Kline
		var openMs, closeMs int64
		if err := rows.Scan(&openMs, &k.Open, &k.High, &k.Low, &k.Close, &k.Volume, &closeMs, &k.QuoteVolume, &k.Trades); err != nil {
			return nil, fmt.Errorf("store: scan kline: %w", err)
		}
		k.OpenTime = time.UnixMilli(openMs)
		k.CloseTime = time.UnixMilli(closeMs)
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: load klines %s %s: %w", symbol, interval, err)
	}

	// The query sorts newest first so LIMIT keeps the recent tail; callers
	// expect oldest first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// batchSize keeps each INSERT well under MySQL's placeholder limit.
const batchSize = 200

// SaveKlines upserts candles. A candle that was still forming when it was
// stored is overwritten by the finished version on the next save.
func (d *DB) SaveKlines(ctx context.Context, symbol, interval string, klines []binance.Kline) error {
	for start := 0; start < len(klines); start += batchSize {
		end := start + batchSize
		if end > len(klines) {
			end = len(klines)
		}
		if err := d.saveKlineBatch(ctx, symbol, interval, klines[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) saveKlineBatch(ctx context.Context, symbol, interval string, klines []binance.Kline) error {
	if len(klines) == 0 {
		return nil
	}

	const cols = 11
	placeholders := make([]string, 0, len(klines))
	args := make([]any, 0, len(klines)*cols)
	for _, k := range klines {
		placeholders = append(placeholders, "(?,?,?,?,?,?,?,?,?,?,?)")
		args = append(args,
			symbol, interval, k.OpenTime.UnixMilli(), k.CloseTime.UnixMilli(),
			k.Open, k.High, k.Low, k.Close, k.Volume, k.QuoteVolume, k.Trades)
	}

	q := "INSERT INTO klines (symbol, interval_name, open_time, close_time, `open`, `high`, `low`, `close`, volume, quote_volume, trades) VALUES " +
		strings.Join(placeholders, ",") +
		" ON DUPLICATE KEY UPDATE close_time=VALUES(close_time), `open`=VALUES(`open`), `high`=VALUES(`high`)," +
		" `low`=VALUES(`low`), `close`=VALUES(`close`), volume=VALUES(volume)," +
		" quote_volume=VALUES(quote_volume), trades=VALUES(trades)"

	if _, err := d.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("store: save klines %s %s: %w", symbol, interval, err)
	}
	return nil
}

// LoadListings returns every cached listing date keyed by symbol.
func (d *DB) LoadListings(ctx context.Context) (map[string]time.Time, error) {
	rows, err := d.db.QueryContext(ctx, "SELECT symbol, listed_at FROM listings")
	if err != nil {
		return nil, fmt.Errorf("store: load listings: %w", err)
	}
	defer rows.Close()

	out := make(map[string]time.Time, 1024)
	for rows.Next() {
		var symbol string
		var ms int64
		if err := rows.Scan(&symbol, &ms); err != nil {
			return nil, fmt.Errorf("store: scan listing: %w", err)
		}
		out[symbol] = time.UnixMilli(ms).UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: load listings: %w", err)
	}
	return out, nil
}

// SaveListings stores newly resolved listing dates.
func (d *DB) SaveListings(ctx context.Context, listed map[string]time.Time) error {
	symbols := make([]string, 0, len(listed))
	for symbol := range listed {
		symbols = append(symbols, symbol)
	}
	sort.Strings(symbols)

	for start := 0; start < len(symbols); start += batchSize {
		end := start + batchSize
		if end > len(symbols) {
			end = len(symbols)
		}
		if err := d.saveListingBatch(ctx, symbols[start:end], listed); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) saveListingBatch(ctx context.Context, symbols []string, listed map[string]time.Time) error {
	if len(symbols) == 0 {
		return nil
	}
	placeholders := make([]string, 0, len(symbols))
	args := make([]any, 0, len(symbols)*2)
	for _, symbol := range symbols {
		placeholders = append(placeholders, "(?,?)")
		args = append(args, symbol, listed[symbol].UnixMilli())
	}

	q := "INSERT INTO listings (symbol, listed_at) VALUES " + strings.Join(placeholders, ",") +
		" ON DUPLICATE KEY UPDATE listed_at=VALUES(listed_at)"
	if _, err := d.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("store: save listings: %w", err)
	}
	return nil
}

// LoadMarketCaps returns every cached market cap keyed by asset ticker, plus
// the age of the freshest row. A missing table row set returns a zero age and
// an empty map, which callers treat as "needs a refresh".
func (d *DB) LoadMarketCaps(ctx context.Context) (map[string]marketcap.Info, time.Time, error) {
	const q = "SELECT asset, coin_id, name, market_cap, cap_rank, fdv, circulating, updated_at FROM market_caps"

	rows, err := d.db.QueryContext(ctx, q)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("store: load market caps: %w", err)
	}
	defer rows.Close()

	out := make(map[string]marketcap.Info, 2048)
	var newest time.Time
	for rows.Next() {
		var asset string
		var info marketcap.Info
		var updated time.Time
		if err := rows.Scan(&asset, &info.ID, &info.Name, &info.MarketCap, &info.Rank, &info.FDV, &info.Circulating, &updated); err != nil {
			return nil, time.Time{}, fmt.Errorf("store: scan market cap: %w", err)
		}
		out[asset] = info
		if updated.After(newest) {
			newest = updated
		}
	}
	if err := rows.Err(); err != nil {
		return nil, time.Time{}, fmt.Errorf("store: load market caps: %w", err)
	}
	return out, newest, nil
}

// SaveMarketCaps upserts the whole snapshot.
func (d *DB) SaveMarketCaps(ctx context.Context, caps map[string]marketcap.Info) error {
	assets := make([]string, 0, len(caps))
	for asset := range caps {
		assets = append(assets, asset)
	}
	sort.Strings(assets) // deterministic batches keep deadlocks unlikely

	for start := 0; start < len(assets); start += batchSize {
		end := start + batchSize
		if end > len(assets) {
			end = len(assets)
		}
		if err := d.saveMarketCapBatch(ctx, assets[start:end], caps); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) saveMarketCapBatch(ctx context.Context, assets []string, caps map[string]marketcap.Info) error {
	if len(assets) == 0 {
		return nil
	}
	placeholders := make([]string, 0, len(assets))
	args := make([]any, 0, len(assets)*7)
	for _, asset := range assets {
		info := caps[asset]
		placeholders = append(placeholders, "(?,?,?,?,?,?,?)")
		args = append(args, asset, info.ID, info.Name, info.MarketCap, info.Rank, info.FDV, info.Circulating)
	}

	q := "INSERT INTO market_caps (asset, coin_id, name, market_cap, cap_rank, fdv, circulating) VALUES " +
		strings.Join(placeholders, ",") +
		" ON DUPLICATE KEY UPDATE coin_id=VALUES(coin_id), name=VALUES(name), market_cap=VALUES(market_cap)," +
		" cap_rank=VALUES(cap_rank), fdv=VALUES(fdv), circulating=VALUES(circulating)"

	if _, err := d.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("store: save market caps: %w", err)
	}
	return nil
}

// Run is one persisted scan, payload being the rendered JSON report.
type Run struct {
	ParamsKey string          `json:"params_key"`
	StartedAt time.Time       `json:"started_at"`
	ElapsedMS int64           `json:"elapsed_ms"`
	Intervals string          `json:"intervals"`
	Scanned   int             `json:"pairs_scanned"`
	Matched   int             `json:"pairs_matched"`
	Payload   json.RawMessage `json:"payload"`
}

// SaveRun stores a completed scan.
func (d *DB) SaveRun(ctx context.Context, r Run) error {
	const q = "INSERT INTO scan_runs (params_key, started_at, elapsed_ms, intervals, pairs_scanned, pairs_matched, payload) " +
		"VALUES (?,?,?,?,?,?,?)"
	_, err := d.db.ExecContext(ctx, q,
		truncate(r.ParamsKey, 191), r.StartedAt.UTC(), r.ElapsedMS, truncate(r.Intervals, 128),
		r.Scanned, r.Matched, []byte(r.Payload))
	if err != nil {
		return fmt.Errorf("store: save run: %w", err)
	}
	return nil
}

// LatestRun returns the most recent stored scan, optionally restricted to one
// parameter set and to runs newer than maxAge. It returns nil when nothing
// matches, which is not an error.
func (d *DB) LatestRun(ctx context.Context, paramsKey string, maxAge time.Duration) (*Run, error) {
	q := "SELECT params_key, started_at, elapsed_ms, intervals, pairs_scanned, pairs_matched, payload FROM scan_runs"
	var where []string
	var args []any
	if paramsKey != "" {
		where = append(where, "params_key = ?")
		args = append(args, truncate(paramsKey, 191))
	}
	if maxAge > 0 {
		where = append(where, "started_at >= ?")
		args = append(args, time.Now().UTC().Add(-maxAge))
	}
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY started_at DESC LIMIT 1"

	var r Run
	var payload []byte
	err := d.db.QueryRowContext(ctx, q, args...).Scan(
		&r.ParamsKey, &r.StartedAt, &r.ElapsedMS, &r.Intervals, &r.Scanned, &r.Matched, &payload)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: latest run: %w", err)
	}
	r.Payload = payload
	return &r, nil
}

// PruneRuns deletes all but the newest keep runs.
func (d *DB) PruneRuns(ctx context.Context, keep int) error {
	if keep <= 0 {
		return nil
	}
	// The subquery is wrapped so MySQL does not reject deleting from a table
	// that is also read in the same statement.
	const q = "DELETE FROM scan_runs WHERE id NOT IN " +
		"(SELECT id FROM (SELECT id FROM scan_runs ORDER BY started_at DESC LIMIT ?) AS keep_rows)"
	if _, err := d.db.ExecContext(ctx, q, keep); err != nil {
		return fmt.Errorf("store: prune runs: %w", err)
	}
	return nil
}

// Stats summarises what is cached, for the startup log line.
type Stats struct {
	Klines     int64
	Pairs      int64
	Runs       int64
	MarketCaps int64
	Listings   int64
}

// Stats counts the cached rows.
func (d *DB) Stats(ctx context.Context) (Stats, error) {
	var s Stats
	row := d.db.QueryRowContext(ctx, "SELECT COUNT(*), COUNT(DISTINCT symbol) FROM klines")
	if err := row.Scan(&s.Klines, &s.Pairs); err != nil {
		return s, fmt.Errorf("store: stats: %w", err)
	}
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM scan_runs").Scan(&s.Runs); err != nil {
		return s, fmt.Errorf("store: stats: %w", err)
	}
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM market_caps").Scan(&s.MarketCaps); err != nil {
		return s, fmt.Errorf("store: stats: %w", err)
	}
	if err := d.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM listings").Scan(&s.Listings); err != nil {
		return s, fmt.Errorf("store: stats: %w", err)
	}
	return s, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
