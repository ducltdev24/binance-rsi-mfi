package scanner

import "fmt"

// Direction is the bias a signal points to.
type Direction string

const (
	// Long means oversold: momentum is stretched to the downside.
	Long Direction = "LONG"
	// Short means overbought.
	Short Direction = "SHORT"
	// Neutral means no threshold was crossed, or RSI and MFI disagree.
	Neutral Direction = "NEUTRAL"
)

// Thresholds are the oversold/overbought levels for both indicators.
type Thresholds struct {
	RSILow  float64
	RSIHigh float64
	MFILow  float64
	MFIHigh float64
}

// Validate checks the levels make sense.
func (t Thresholds) Validate() error {
	if t.RSILow >= t.RSIHigh {
		return fmt.Errorf("rsi-low (%.1f) must be below rsi-high (%.1f)", t.RSILow, t.RSIHigh)
	}
	if t.MFILow >= t.MFIHigh {
		return fmt.Errorf("mfi-low (%.1f) must be below mfi-high (%.1f)", t.MFILow, t.MFIHigh)
	}
	return nil
}

// DefaultThresholds are the classic 30/70 and 20/80 levels.
func DefaultThresholds() Thresholds {
	return Thresholds{RSILow: 30, RSIHigh: 70, MFILow: 20, MFIHigh: 80}
}

// Signal is the verdict for one symbol on one interval.
type Signal struct {
	Direction Direction `json:"direction"`
	// Strength is 2 when RSI and MFI agree, 1 when only one crossed, 0 otherwise.
	Strength int    `json:"strength"`
	Label    string `json:"label"`
}

// Triggered reports whether the signal is actionable.
func (s Signal) Triggered() bool { return s.Direction != Neutral }

// Evaluate classifies an (RSI, MFI) pair against the thresholds.
func Evaluate(rsi, mfi float64, t Thresholds) Signal {
	rsiLong, rsiShort := rsi <= t.RSILow, rsi >= t.RSIHigh
	mfiLong, mfiShort := mfi <= t.MFILow, mfi >= t.MFIHigh

	switch {
	// Conflicting readings first: one indicator oversold while the other is
	// overbought is noise, not a setup.
	case (rsiLong && mfiShort) || (rsiShort && mfiLong):
		return Signal{Direction: Neutral, Label: "conflict"}
	case rsiLong && mfiLong:
		return Signal{Direction: Long, Strength: 2, Label: "RSI+MFI oversold"}
	case rsiShort && mfiShort:
		return Signal{Direction: Short, Strength: 2, Label: "RSI+MFI overbought"}
	case rsiLong:
		return Signal{Direction: Long, Strength: 1, Label: "RSI oversold"}
	case rsiShort:
		return Signal{Direction: Short, Strength: 1, Label: "RSI overbought"}
	case mfiLong:
		return Signal{Direction: Long, Strength: 1, Label: "MFI oversold"}
	case mfiShort:
		return Signal{Direction: Short, Strength: 1, Label: "MFI overbought"}
	default:
		return Signal{Direction: Neutral, Label: "-"}
	}
}

// ParseDirection maps a CLI value to a Direction filter.
func ParseDirection(s string) (Direction, error) {
	switch s {
	case "long":
		return Long, nil
	case "short":
		return Short, nil
	case "both", "all", "":
		return "", nil
	default:
		return "", fmt.Errorf("unknown side %q (want long, short or both)", s)
	}
}
