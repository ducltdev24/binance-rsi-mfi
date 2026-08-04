package indicator

import "fmt"

// MFI returns the Money Flow Index: a volume-weighted RSI built on the
// typical price (high+low+close)/3. The first period values are NaN.
func MFI(highs, lows, closes, volumes []float64, period int) ([]float64, error) {
	if period < 2 {
		return nil, fmt.Errorf("indicator: mfi period must be >= 2, got %d", period)
	}
	n := len(closes)
	if len(highs) != n || len(lows) != n || len(volumes) != n {
		return nil, fmt.Errorf("indicator: mfi inputs must have equal length (h=%d l=%d c=%d v=%d)",
			len(highs), len(lows), len(closes), len(volumes))
	}
	if n < period+1 {
		return nil, fmt.Errorf("%w: mfi(%d) needs %d candles, got %d", ErrNotEnoughData, period, period+1, n)
	}

	typical := make([]float64, n)
	for i := 0; i < n; i++ {
		typical[i] = (highs[i] + lows[i] + closes[i]) / 3
	}

	// Money flow is classified by the direction of the typical price. An
	// unchanged typical price counts as neither positive nor negative.
	pos := make([]float64, n)
	neg := make([]float64, n)
	for i := 1; i < n; i++ {
		flow := typical[i] * volumes[i]
		switch {
		case typical[i] > typical[i-1]:
			pos[i] = flow
		case typical[i] < typical[i-1]:
			neg[i] = flow
		}
	}

	// Prefix sums so each window is O(1); pre[i] = sum of values[0..i-1].
	prePos := prefixSum(pos)
	preNeg := prefixSum(neg)

	out := nanSeries(n)
	for i := period; i < n; i++ {
		lo := i - period + 1
		sumPos := prePos[i+1] - prePos[lo]
		sumNeg := preNeg[i+1] - preNeg[lo]
		out[i] = mfiFromFlows(sumPos, sumNeg)
	}
	return out, nil
}

func mfiFromFlows(sumPos, sumNeg float64) float64 {
	switch {
	case sumPos == 0 && sumNeg == 0:
		return 50 // no money moved in either direction
	case sumNeg == 0:
		return 100
	case sumPos == 0:
		return 0
	}
	ratio := sumPos / sumNeg
	return 100 - 100/(1+ratio)
}

func prefixSum(v []float64) []float64 {
	out := make([]float64, len(v)+1)
	for i, x := range v {
		out[i+1] = out[i] + x
	}
	return out
}
