package memory

import (
	"testing"
	"time"
)

// A day ends one second before the first instant of the next, where it is:
// also where a clock change skips or repeats midnight.
func TestLastDayEndsWithTheDayWhereItIs(t *testing.T) {
	zone := func(name string) *time.Location {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skip(err)
		}
		return loc
	}
	for _, c := range []struct {
		day  string
		loc  *time.Location
		want string
	}{
		{"2026-03-02", time.UTC, "2026-03-02T23:59:59Z"},
		{"2026-11-13", zone("Europe/Berlin"), "2026-11-13T22:59:59Z"},
		{"2026-09-05", zone("America/Santiago"), "2026-09-06T03:59:59Z"}, // 2026-09-06 starts at 01:00 -03
		{"2026-09-06", zone("America/Santiago"), "2026-09-07T02:59:59Z"},
		{"2026-04-04", zone("America/Santiago"), "2026-04-05T03:59:59Z"}, // its last hour comes twice
		{"2026-10-31", zone("America/Havana"), "2026-11-01T03:59:59Z"},   // 2026-11-01 01:00 -04 becomes 00:00 -05: midnight twice, the first counts
		{"no day", time.UTC, "0001-01-01T00:00:00Z"},
	} {
		if got := LastDay(c.day, c.loc).UTC().Format(time.RFC3339); got != c.want {
			t.Errorf("LastDay(%q, %s) = %s, want %s", c.day, c.loc, got, c.want)
		}
	}
}
