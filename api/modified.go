package api

import (
	"fmt"
	"strings"
	"time"
)

// modifiedLayout is RFC 3339 with milliseconds, the precision of modified_at.
const modifiedLayout = "2006-01-02T15:04:05.000Z07:00"

// NormalizeModifiedAt converts a modification time to what the server stores,
// UTC with millisecond precision, and rejects times that RFC 3339 cannot
// express. Any other time is accepted, the future included: it is the
// client's clock, and the server derives nothing from it.
func NormalizeModifiedAt(t time.Time) (time.Time, error) {
	t = t.UTC().Truncate(time.Millisecond)
	if y := t.Year(); y < 1 || y > 9999 {
		return time.Time{}, fmt.Errorf("modified_at is outside the years 1-9999")
	}
	return t, nil
}

// FormatModifiedAt renders t for X-Vela-Modified-At.
func FormatModifiedAt(t time.Time) string {
	return t.UTC().Truncate(time.Millisecond).Format(modifiedLayout)
}

// ParseModifiedAt parses an RFC 3339 time with an optional fraction.
func ParseModifiedAt(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid modification time %q: want RFC 3339, e.g. 2026-12-26T12:00:00.123Z", s)
	}
	return NormalizeModifiedAt(t)
}
