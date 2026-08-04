package scanner

import "testing"

func TestEvaluate(t *testing.T) {
	th := DefaultThresholds()

	cases := []struct {
		name      string
		rsi, mfi  float64
		direction Direction
		strength  int
	}{
		{"both oversold", 25, 15, Long, 2},
		{"both overbought", 75, 85, Short, 2},
		{"rsi only oversold", 28, 50, Long, 1},
		{"mfi only oversold", 45, 18, Long, 1},
		{"rsi only overbought", 72, 50, Short, 1},
		{"mfi only overbought", 55, 90, Short, 1},
		{"neutral", 50, 50, Neutral, 0},
		{"conflict oversold rsi, overbought mfi", 25, 85, Neutral, 0},
		{"conflict overbought rsi, oversold mfi", 80, 10, Neutral, 0},
		{"exactly on the levels", 30, 20, Long, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(tc.rsi, tc.mfi, th)
			if got.Direction != tc.direction || got.Strength != tc.strength {
				t.Errorf("got %s/%d (%s), want %s/%d", got.Direction, got.Strength, got.Label, tc.direction, tc.strength)
			}
			if got.Triggered() != (tc.direction != Neutral) {
				t.Errorf("Triggered() = %v for %s", got.Triggered(), got.Direction)
			}
		})
	}
}

func TestThresholdsValidate(t *testing.T) {
	if err := DefaultThresholds().Validate(); err != nil {
		t.Fatalf("defaults should be valid: %v", err)
	}
	bad := Thresholds{RSILow: 70, RSIHigh: 30, MFILow: 20, MFIHigh: 80}
	if err := bad.Validate(); err == nil {
		t.Error("want error when rsi-low is above rsi-high")
	}
}

func TestParseDirection(t *testing.T) {
	for in, want := range map[string]Direction{"long": Long, "short": Short, "both": "", "": ""} {
		got, err := ParseDirection(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ParseDirection("sideways"); err == nil {
		t.Error("want error for unknown side")
	}
}
