package binance

import (
	"encoding/json"
	"testing"
	"time"
)

func TestKlineUnmarshal(t *testing.T) {
	raw := `[[1499040000000,"0.01634790","0.80000000","0.01575800","0.01577100","148976.11427815",1499644799999,"2434.19055334",308,"1756.87402397","28.46694368","0"]]`

	var got []Kline
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d klines, want 1", len(got))
	}

	k := got[0]
	if k.Open != 0.01634790 || k.High != 0.8 || k.Low != 0.015758 || k.Close != 0.015771 {
		t.Errorf("ohlc mismatch: %+v", k)
	}
	if k.Volume != 148976.11427815 || k.QuoteVolume != 2434.19055334 || k.Trades != 308 {
		t.Errorf("volume/trades mismatch: %+v", k)
	}
	if want := time.UnixMilli(1499040000000); !k.OpenTime.Equal(want) {
		t.Errorf("open time: got %v, want %v", k.OpenTime, want)
	}
	if !k.Closed(time.UnixMilli(1499644800000)) {
		t.Error("candle should be closed one ms after its close time")
	}
	if k.Closed(time.UnixMilli(1499644799000)) {
		t.Error("candle should still be open before its close time")
	}
}

func TestKlineUnmarshalShortArray(t *testing.T) {
	var k Kline
	if err := json.Unmarshal([]byte(`[1,"2","3"]`), &k); err == nil {
		t.Fatal("want error for truncated kline array")
	}
}

func TestTickerUnmarshal(t *testing.T) {
	raw := `{"symbol":"BTCUSDT","lastPrice":"64000.10","priceChangePercent":"-1.25","quoteVolume":"1234567.89","volume":"19.5"}`
	var got Ticker24h
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Symbol != "BTCUSDT" || got.LastPrice != 64000.10 || got.PriceChangePercent != -1.25 || got.QuoteVolume != 1234567.89 {
		t.Errorf("unexpected ticker: %+v", got)
	}
}
