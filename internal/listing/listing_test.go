package listing

import (
	"testing"
	"time"
)

func TestClassOf(t *testing.T) {
	now := time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC)
	daysAgo := func(d int) time.Time { return now.AddDate(0, 0, -d) }

	cases := []struct {
		name     string
		listedAt time.Time
		want     Class
	}{
		{"listed today", now, New},
		{"89 days", daysAgo(89), New},
		{"90 days", daysAgo(90), Recent},
		{"364 days", daysAgo(364), Recent},
		{"365 days", daysAgo(365), Established},
		{"two years", daysAgo(730), Established},
		{"three years", daysAgo(3 * 365), Veteran},
		{"binance launch", time.Date(2017, 8, 17, 0, 0, 0, 0, time.UTC), Veteran},
		{"no date", time.Time{}, UnknownAge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassOf(tc.listedAt, now); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseList(t *testing.T) {
	got, err := ParseList("new, VETERAN ,")
	if err != nil {
		t.Fatalf("ParseList: %v", err)
	}
	if len(got) != 2 || got[0] != New || got[1] != Veteran {
		t.Errorf("got %v, want [new veteran]", got)
	}
	if got, err := ParseList(""); err != nil || got != nil {
		t.Errorf("empty list should parse to nil: %v, %v", got, err)
	}
	if _, err := ParseList("ancient"); err == nil {
		t.Error("want an error for an unknown class")
	}
}

func TestParseDate(t *testing.T) {
	got, err := ParseDate("2025-01-31")
	if err != nil {
		t.Fatalf("ParseDate: %v", err)
	}
	want := time.Date(2025, 1, 31, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}

	if zero, err := ParseDate("  "); err != nil || !zero.IsZero() {
		t.Errorf("blank should mean no boundary: %v, %v", zero, err)
	}
	if _, err := ParseDate("31/01/2025"); err == nil {
		t.Error("want an error for a non ISO date")
	}
}

func TestClassesCoverEveryBucket(t *testing.T) {
	now := time.Now()
	seen := map[Class]bool{}
	for _, days := range []int{0, 100, 500, 2000} {
		seen[ClassOf(now.AddDate(0, 0, -days), now)] = true
	}
	seen[ClassOf(time.Time{}, now)] = true

	for _, c := range Classes() {
		if !seen[c] {
			t.Errorf("no sample produced class %q", c)
		}
	}
}
