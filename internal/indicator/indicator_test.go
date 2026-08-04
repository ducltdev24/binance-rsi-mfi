package indicator

import (
	"errors"
	"math"
	"testing"
)

const eps = 1e-6

func closeEnough(got, want float64) bool { return math.Abs(got-want) < eps }

// Hand-computed reference series, closes = 10, 11, 10, 12, 11, 13.
var testCloses = []float64{10, 11, 10, 12, 11, 13}

func TestRSISMA(t *testing.T) {
	got, err := RSI(testCloses, 3, SMA)
	if err != nil {
		t.Fatalf("RSI: %v", err)
	}
	for i := 0; i < 3; i++ {
		if !math.IsNaN(got[i]) {
			t.Errorf("index %d: want NaN warm-up, got %v", i, got[i])
		}
	}
	want := map[int]float64{3: 75, 4: 50, 5: 80}
	for i, w := range want {
		if !closeEnough(got[i], w) {
			t.Errorf("index %d: got %.6f, want %.6f", i, got[i], w)
		}
	}
}

func TestRSIWilder(t *testing.T) {
	got, err := RSI(testCloses, 3, Wilder)
	if err != nil {
		t.Fatalf("RSI: %v", err)
	}
	want := map[int]float64{3: 75, 4: 100 - 100/2.2, 5: 75}
	for i, w := range want {
		if !closeEnough(got[i], w) {
			t.Errorf("index %d: got %.6f, want %.6f", i, got[i], w)
		}
	}
}

func TestRSIExtremes(t *testing.T) {
	up := []float64{1, 2, 3, 4, 5, 6, 7, 8}
	down := []float64{8, 7, 6, 5, 4, 3, 2, 1}
	flat := []float64{5, 5, 5, 5, 5, 5, 5, 5}

	for _, tc := range []struct {
		name   string
		closes []float64
		want   float64
	}{
		{"uptrend", up, 100},
		{"downtrend", down, 0},
		{"flat", flat, 50},
	} {
		for _, s := range []Smoothing{Wilder, SMA} {
			series, err := RSI(tc.closes, 3, s)
			if err != nil {
				t.Fatalf("%s/%s: %v", tc.name, s, err)
			}
			last, ok := Last(series)
			if !ok {
				t.Fatalf("%s/%s: no value produced", tc.name, s)
			}
			if !closeEnough(last, tc.want) {
				t.Errorf("%s/%s: got %.4f, want %.4f", tc.name, s, last, tc.want)
			}
		}
	}
}

func TestRSINotEnoughData(t *testing.T) {
	_, err := RSI([]float64{1, 2, 3}, 14, Wilder)
	if !errors.Is(err, ErrNotEnoughData) {
		t.Fatalf("got %v, want ErrNotEnoughData", err)
	}
}

func TestMFI(t *testing.T) {
	// high = low = close makes the typical price equal to the close, and unit
	// volume makes money flow equal to the typical price.
	vols := []float64{1, 1, 1, 1, 1, 1}
	got, err := MFI(testCloses, testCloses, testCloses, vols, 3)
	if err != nil {
		t.Fatalf("MFI: %v", err)
	}
	for i := 0; i < 3; i++ {
		if !math.IsNaN(got[i]) {
			t.Errorf("index %d: want NaN warm-up, got %v", i, got[i])
		}
	}
	want := map[int]float64{
		3: 100 - 100/(1+23.0/10.0),
		4: 100 - 100/(1+12.0/21.0),
		5: 100 - 100/(1+25.0/11.0),
	}
	for i, w := range want {
		if !closeEnough(got[i], w) {
			t.Errorf("index %d: got %.6f, want %.6f", i, got[i], w)
		}
	}
}

func TestMFIFlatTypicalPrice(t *testing.T) {
	// No typical-price change at all: neither positive nor negative flow.
	c := []float64{5, 5, 5, 5, 5, 5}
	v := []float64{9, 9, 9, 9, 9, 9}
	got, err := MFI(c, c, c, v, 3)
	if err != nil {
		t.Fatalf("MFI: %v", err)
	}
	last, _ := Last(got)
	if !closeEnough(last, 50) {
		t.Errorf("got %.4f, want 50", last)
	}
}

func TestMFIMismatchedLengths(t *testing.T) {
	if _, err := MFI([]float64{1, 2}, []float64{1}, []float64{1, 2}, []float64{1, 2}, 2); err == nil {
		t.Fatal("want error for mismatched input lengths")
	}
}

func TestParseSmoothing(t *testing.T) {
	if s, err := ParseSmoothing("sma"); err != nil || s != SMA {
		t.Errorf("sma: got %v, %v", s, err)
	}
	if s, err := ParseSmoothing(""); err != nil || s != Wilder {
		t.Errorf("default: got %v, %v", s, err)
	}
	if _, err := ParseSmoothing("ema"); err == nil {
		t.Error("want error for unknown smoothing")
	}
}
