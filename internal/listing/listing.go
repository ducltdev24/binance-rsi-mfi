// Package listing classifies pairs by how long they have been trading on
// Binance.
//
// There is no listing-date field in the API, but the open time of a pair's
// very first candle is exactly that date, and it never changes once the pair
// exists — which makes it cheap to cache forever.
package listing

import (
	"fmt"
	"strings"
	"time"
)

// Class is a coarse age bucket for a listing.
type Class string

const (
	// New is less than 90 days old.
	New Class = "new"
	// Recent is 90 days to a year old.
	Recent Class = "recent"
	// Established is one to three years old.
	Established Class = "established"
	// Veteran is three years or older.
	Veteran Class = "veteran"
	// UnknownAge means no listing date was resolved for the pair.
	UnknownAge Class = "unknown"
)

// Class boundaries.
const (
	NewMax         = 90 * 24 * time.Hour
	RecentMax      = 365 * 24 * time.Hour
	EstablishedMax = 3 * 365 * 24 * time.Hour
)

var order = []Class{New, Recent, Established, Veteran, UnknownAge}

// Classes returns every class from newest to oldest.
func Classes() []Class { return append([]Class(nil), order...) }

// ClassOf buckets a listing date. A zero date is UnknownAge.
func ClassOf(listedAt, now time.Time) Class {
	if listedAt.IsZero() {
		return UnknownAge
	}
	switch age := now.Sub(listedAt); {
	case age < NewMax:
		return New
	case age < RecentMax:
		return Recent
	case age < EstablishedMax:
		return Established
	default:
		return Veteran
	}
}

// String returns the class slug.
func (c Class) String() string { return string(c) }

// Parse converts a CLI or query value into a Class.
func Parse(s string) (Class, error) {
	c := Class(strings.ToLower(strings.TrimSpace(s)))
	for _, known := range order {
		if c == known {
			return c, nil
		}
	}
	return "", fmt.Errorf("unknown listing age %q (want new, recent, established, veteran or unknown)", s)
}

// ParseList converts a comma-separated list of classes.
func ParseList(s string) ([]Class, error) {
	var out []Class
	for _, part := range strings.Split(s, ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		c, err := Parse(part)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// ParseDate reads a YYYY-MM-DD boundary as UTC midnight. An empty string
// returns the zero time, meaning "no boundary".
func ParseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid date %q (want YYYY-MM-DD)", s)
	}
	return t.UTC(), nil
}
