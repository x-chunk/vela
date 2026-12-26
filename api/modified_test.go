package api

import (
	"encoding/json"
	"testing"
	"time"
)

func TestModifiedAt(t *testing.T) {
	t.Parallel()
	in := time.Date(2026, 1, 2, 3, 4, 5, 678_912_345, time.FixedZone("", 5*3600))
	if s := FormatModifiedAt(in); s != "2026-01-01T22:04:05.678Z" {
		t.Errorf("format = %s", s)
	}
	for s, want := range map[string]int64{
		"2026-01-02T03:04:05Z":          1767323045000,
		"2026-01-02T03:04:05.1239Z":     1767323045123,
		" 2026-01-02T08:04:05.5+05:00 ": 1767323045500,
		"1969-12-31T23:59:59.999Z":      -1,
	} {
		if got, err := ParseModifiedAt(s); err != nil || got.UnixMilli() != want || got.Location() != time.UTC {
			t.Errorf("parse %q = %v, %v", s, got, err)
		}
	}
	// Offsets can push an otherwise valid time out of the years JSON allows.
	for _, s := range []string{"", "yesterday", "2026-01-02", "1767323045", "9999-12-31T23:59:59-01:00", "0001-01-01T00:00:00+01:00"} {
		if got, err := ParseModifiedAt(s); err == nil {
			t.Errorf("parse %q accepted: %v", s, got)
		}
	}
	for s, want := range map[string]Optional[time.Time]{
		`{"modified_at":null}`:                       Null[time.Time](),
		`{"modified_at":"2026-01-02T03:04:05.123Z"}`: Some(time.Date(2026, 1, 2, 3, 4, 5, 123_000_000, time.UTC)),
	} {
		var p ObjectPatch
		if err := json.Unmarshal([]byte(s), &p); err != nil || p.ModifiedAt != want || p.IsEmpty() {
			t.Errorf("%s = %+v, %v", s, p, err)
		}
		if b, err := json.Marshal(p); err != nil || string(b) != s {
			t.Errorf("round trip of %s = %s, %v", s, b, err)
		}
	}
}
