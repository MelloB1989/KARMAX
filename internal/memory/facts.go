package memory

import (
	"strings"
	"time"
)

// LastDay is when something that is so until a day ends: with that day, where
// loc is. It is zero for what is no day.
func LastDay(day string, loc *time.Location) time.Time {
	t, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(day), loc)
	if err != nil {
		return time.Time{}
	}
	return t.AddDate(0, 0, 1).Add(-time.Second)
}
