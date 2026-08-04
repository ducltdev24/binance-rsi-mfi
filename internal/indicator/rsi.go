// Package indicator implements the momentum indicators used by the scanner.
// Every function returns a series aligned index-for-index with its input;
// positions that cannot be computed yet hold math.NaN().
package indicator

import (
	"errors"
	"fmt"
	"math"
)

// ErrNotEnoughData means the input series is shorter than the indicator needs.
var ErrNotEnoughData = errors.New("indicator: not enough data")

// Smoothing selects how the average gain/loss is averaged.
type Smoothing int

const (
	// Wilder is the original RSI smoothing (RMA) and matches TradingView.
	Wilder Smoothing = iota
	// SMA uses a plain rolling mean; it reacts faster and is what several
	// simple pandas implementations do.
	SMA
)

// ParseSmoothing maps a CLI value to a Smoothing.
func ParseSmoothing(s string) (Smoothing, error) {
	switch s {
	case "wilder", "rma", "":
		return Wilder, nil
	case "sma":
		return SMA, nil
	default:
		return Wilder, fmt.Errorf("unknown smoothing %q (want wilder or sma)", s)
	}
}

func (s Smoothing) String() string {
	if s == SMA {
		return "sma"
	}
	return "wilder"
}

// RSI returns the Relative Strength Index of closes. The first period values
// are NaN because RSI needs period price changes to start.
func RSI(closes []float64, period int, smoothing Smoothing) ([]float64, error) {
	if period < 2 {
		return nil, fmt.Errorf("indicator: rsi period must be >= 2, got %d", period)
	}
	if len(closes) < period+1 {
		return nil, fmt.Errorf("%w: rsi(%d) needs %d closes, got %d", ErrNotEnoughData, period, period+1, len(closes))
	}

	out := nanSeries(len(closes))
	gains := make([]float64, len(closes))
	losses := make([]float64, len(closes))
	for i := 1; i < len(closes); i++ {
		switch d := closes[i] - closes[i-1]; {
		case d > 0:
			gains[i] = d
		case d < 0:
			losses[i] = -d
		}
	}

	if smoothing == SMA {
		for i := period; i < len(closes); i++ {
			var g, l float64
			for j := i - period + 1; j <= i; j++ {
				g += gains[j]
				l += losses[j]
			}
			out[i] = rsiFromAverages(g/float64(period), l/float64(period))
		}
		return out, nil
	}

	// Wilder: seed with the simple average of the first period changes, then
	// smooth with avg = (avg*(period-1) + current) / period.
	var sumG, sumL float64
	for i := 1; i <= period; i++ {
		sumG += gains[i]
		sumL += losses[i]
	}
	avgG := sumG / float64(period)
	avgL := sumL / float64(period)
	out[period] = rsiFromAverages(avgG, avgL)

	p := float64(period)
	for i := period + 1; i < len(closes); i++ {
		avgG = (avgG*(p-1) + gains[i]) / p
		avgL = (avgL*(p-1) + losses[i]) / p
		out[i] = rsiFromAverages(avgG, avgL)
	}
	return out, nil
}

func rsiFromAverages(avgGain, avgLoss float64) float64 {
	switch {
	case avgLoss == 0 && avgGain == 0:
		return 50 // completely flat window: no momentum either way
	case avgLoss == 0:
		return 100
	case avgGain == 0:
		return 0
	}
	rs := avgGain / avgLoss
	return 100 - 100/(1+rs)
}

func nanSeries(n int) []float64 {
	s := make([]float64, n)
	nan := math.NaN()
	for i := range s {
		s[i] = nan
	}
	return s
}

// Last returns the most recent non-NaN value of a series.
func Last(series []float64) (float64, bool) {
	for i := len(series) - 1; i >= 0; i-- {
		if !math.IsNaN(series[i]) {
			return series[i], true
		}
	}
	return 0, false
}
