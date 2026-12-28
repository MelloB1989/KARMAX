package config

import (
	"fmt"
	"time"
)

// Tasks is how fleetd treats tasks whose agents have stopped.
type Tasks struct {
	// CloseReportedAfter is how long after its agent reported a task done,
	// with nothing sent since, fleetd closes it by itself; and how long one
	// that asks may go unanswered before a reminder. Default 1h; 0 is off.
	CloseReportedAfter *time.Duration `yaml:"close_reported_after"`
}

// CloseAfter is CloseReportedAfter with its default; 0 is off.
func (t Tasks) CloseAfter() time.Duration {
	if t.CloseReportedAfter == nil {
		return time.Hour
	}
	return *t.CloseReportedAfter
}

func (t Tasks) validate() error {
	if d := t.CloseAfter(); d < 0 {
		return fmt.Errorf("tasks: close_reported_after %s: want a duration, or 0 for never", d)
	}
	return nil
}
