package binance

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// Kline is one candlestick returned by GET /api/v3/klines.
type Kline struct {
	OpenTime    time.Time
	Open        float64
	High        float64
	Low         float64
	Close       float64
	Volume      float64
	CloseTime   time.Time
	QuoteVolume float64
	Trades      int64
}

// Closed reports whether the candle is already finished at time now.
func (k Kline) Closed(now time.Time) bool { return now.After(k.CloseTime) }

// UnmarshalJSON decodes the positional array Binance uses for klines:
// [openTime, open, high, low, close, volume, closeTime, quoteVolume, trades, ...]
func (k *Kline) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("kline: %w", err)
	}
	if len(raw) < 9 {
		return fmt.Errorf("kline: expected at least 9 fields, got %d", len(raw))
	}

	fields := []struct {
		idx int
		dst *float64
	}{
		{1, &k.Open},
		{2, &k.High},
		{3, &k.Low},
		{4, &k.Close},
		{5, &k.Volume},
		{7, &k.QuoteVolume},
	}
	for _, f := range fields {
		v, err := rawFloat(raw[f.idx])
		if err != nil {
			return fmt.Errorf("kline field %d: %w", f.idx, err)
		}
		*f.dst = v
	}

	openMs, err := rawInt(raw[0])
	if err != nil {
		return fmt.Errorf("kline openTime: %w", err)
	}
	closeMs, err := rawInt(raw[6])
	if err != nil {
		return fmt.Errorf("kline closeTime: %w", err)
	}
	k.Trades, err = rawInt(raw[8])
	if err != nil {
		return fmt.Errorf("kline trades: %w", err)
	}

	k.OpenTime = time.UnixMilli(openMs)
	k.CloseTime = time.UnixMilli(closeMs)
	return nil
}

// SymbolInfo is the subset of exchangeInfo we care about.
type SymbolInfo struct {
	Symbol                 string `json:"symbol"`
	Status                 string `json:"status"`
	BaseAsset              string `json:"baseAsset"`
	QuoteAsset             string `json:"quoteAsset"`
	IsSpotTradingAllowed   bool   `json:"isSpotTradingAllowed"`
	IsMarginTradingAllowed bool   `json:"isMarginTradingAllowed"`
}

type exchangeInfoResponse struct {
	Symbols []SymbolInfo `json:"symbols"`
}

// Ticker24h is one entry of GET /api/v3/ticker/24hr.
type Ticker24h struct {
	Symbol             string  `json:"symbol"`
	LastPrice          float64 `json:"lastPrice,string"`
	PriceChangePercent float64 `json:"priceChangePercent,string"`
	QuoteVolume        float64 `json:"quoteVolume,string"`
	Volume             float64 `json:"volume,string"`
}

// APIError is a non-2xx response from Binance.
type APIError struct {
	StatusCode int
	Endpoint   string
	Code       int    `json:"code"`
	Msg        string `json:"msg"`
	Body       string `json:"-"`
}

func (e *APIError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("binance %s: http %d: code %d: %s", e.Endpoint, e.StatusCode, e.Code, e.Msg)
	}
	return fmt.Sprintf("binance %s: http %d: %s", e.Endpoint, e.StatusCode, truncate(e.Body, 200))
}

func rawFloat(r json.RawMessage) (float64, error) {
	var s string
	if err := json.Unmarshal(r, &s); err == nil {
		return strconv.ParseFloat(s, 64)
	}
	var f float64
	if err := json.Unmarshal(r, &f); err != nil {
		return 0, fmt.Errorf("not a number: %s", truncate(string(r), 40))
	}
	return f, nil
}

func rawInt(r json.RawMessage) (int64, error) {
	var n int64
	if err := json.Unmarshal(r, &n); err == nil {
		return n, nil
	}
	var s string
	if err := json.Unmarshal(r, &s); err != nil {
		return 0, fmt.Errorf("not an integer: %s", truncate(string(r), 40))
	}
	return strconv.ParseInt(s, 10, 64)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
