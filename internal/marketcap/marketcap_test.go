package marketcap

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestTierOf(t *testing.T) {
	cases := []struct {
		cap  float64
		want Tier
	}{
		{1.2e12, Large},
		{10e9, Large},
		{9.99e9, Mid},
		{1e9, Mid},
		{999e6, Small},
		{100e6, Small},
		{99e6, Micro},
		{1, Micro},
		{0, Unknown},
		{-5, Unknown},
	}
	for _, tc := range cases {
		if got := TierOf(tc.cap); got != tc.want {
			t.Errorf("TierOf(%g) = %q, want %q", tc.cap, got, tc.want)
		}
	}
}

func TestParseTierList(t *testing.T) {
	got, err := ParseTierList("large, MID ,")
	if err != nil {
		t.Fatalf("ParseTierList: %v", err)
	}
	if len(got) != 2 || got[0] != Large || got[1] != Mid {
		t.Errorf("got %v, want [large mid]", got)
	}
	if _, err := ParseTierList("huge"); err == nil {
		t.Error("want an error for an unknown tier")
	}
}

// fakeGecko serves paged coin lists and counts requests.
func fakeGecko(t *testing.T, pages [][]coinMarket) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 || page > len(pages) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, "[]")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(pages[page-1]); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestFetchKeepsHighestRankedTicker(t *testing.T) {
	// Two coins share the ticker UNI; the ranked one must win, and it arrives
	// second to prove ordering is not what decides it.
	srv, calls := fakeGecko(t, [][]coinMarket{
		{
			{ID: "bitcoin", Symbol: "btc", Name: "Bitcoin", MarketCap: 1.2e12, MarketCapRank: 1},
			{ID: "uni-copycat", Symbol: "uni", Name: "Copycat", MarketCap: 5e6, MarketCapRank: 1800},
		},
		{
			{ID: "uniswap", Symbol: "uni", Name: "Uniswap", MarketCap: 4e9, MarketCapRank: 30},
			{ID: "no-cap", Symbol: "nocap", Name: "No Cap", MarketCap: 0, MarketCapRank: 0},
		},
	})

	c := New(WithBaseURL(srv.URL), WithPause(time.Millisecond))
	caps, err := c.Fetch(context.Background(), 2, nil)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if got := int(*calls); got != 2 {
		t.Errorf("made %d requests, want 2", got)
	}
	if _, ok := caps["NOCAP"]; ok {
		t.Error("coins without a market cap should be skipped")
	}
	uni, ok := caps["UNI"]
	if !ok {
		t.Fatal("UNI missing")
	}
	if uni.ID != "uniswap" {
		t.Errorf("got %q, want the better ranked uniswap", uni.ID)
	}
	if TierOf(caps["BTC"].MarketCap) != Large {
		t.Errorf("BTC should be a large cap, got %v", caps["BTC"].MarketCap)
	}
}

func TestFetchKeepsPartialDataOnFailure(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]coinMarket{
				{ID: "bitcoin", Symbol: "btc", MarketCap: 1e12, MarketCapRank: 1},
			})
			return
		}
		// Every later page is rate limited.
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c := New(WithBaseURL(srv.URL), WithPause(time.Millisecond))
	c.maxRetry = 0 // do not sit through the backoff in a test

	caps, err := c.Fetch(context.Background(), 3, nil)
	if err != nil {
		t.Fatalf("a rate limit after page 1 should not discard page 1: %v", err)
	}
	if len(caps) != 1 || caps["BTC"].MarketCap != 1e12 {
		t.Errorf("got %v, want just BTC", caps)
	}
}

func TestFetchReportsProgress(t *testing.T) {
	srv, _ := fakeGecko(t, [][]coinMarket{
		{{ID: "a", Symbol: "a", MarketCap: 1e9, MarketCapRank: 1}},
		{{ID: "b", Symbol: "b", MarketCap: 2e8, MarketCapRank: 2}},
	})

	var seen [][2]int
	c := New(WithBaseURL(srv.URL), WithPause(time.Millisecond))
	if _, err := c.Fetch(context.Background(), 2, func(done, total int) {
		seen = append(seen, [2]int{done, total})
	}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(seen) != 2 || seen[0] != [2]int{1, 2} || seen[1] != [2]int{2, 2} {
		t.Errorf("got %v, want [[1 2] [2 2]]", seen)
	}
}

func TestFetchErrorsWhenNothingReturned(t *testing.T) {
	srv, _ := fakeGecko(t, nil)
	c := New(WithBaseURL(srv.URL), WithPause(time.Millisecond))
	if _, err := c.Fetch(context.Background(), 1, nil); err == nil {
		t.Error("want an error when the API returns no coins at all")
	}
}

func TestAPIKeyIsSentAndSpeedsUpPolling(t *testing.T) {
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-cg-demo-api-key")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]coinMarket{{ID: "a", Symbol: "a", MarketCap: 1, MarketCapRank: 1}})
	}))
	defer srv.Close()

	c := New(WithBaseURL(srv.URL), WithAPIKey("demo-key"))
	if c.pause >= 15*time.Second {
		t.Errorf("an API key should shorten the pause, got %s", c.pause)
	}
	if _, err := c.Fetch(context.Background(), 1, nil); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if gotKey != "demo-key" {
		t.Errorf("got header %q, want demo-key", gotKey)
	}
}
