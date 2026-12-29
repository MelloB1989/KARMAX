package config

import (
	"fmt"
	"time"

	"gopkg.in/yaml.v3"
)

// Tasks is how fleetd treats tasks whose agents have stopped.
type Tasks struct {
	// CloseReportedAfter is how long after its agent reported a task done,
	// with nothing sent since, fleetd closes it by itself; and how long one
	// that asks may go unanswered before a reminder. Default 1h; 0 is off: then
	// a follow-up opens no closed task again either.
	CloseReportedAfter *OffDuration `yaml:"close_reported_after"`
	// RemindLeads tells a project's lead that stands idle of what waits for it, and then the operator; on unless false.
	RemindLeads *bool `yaml:"remind_leads"`
}

// RemindsLeads is RemindLeads with its default.
func (t Tasks) RemindsLeads() bool { return t.RemindLeads == nil || *t.RemindLeads }

// OffDuration is a duration that may be a bare 0, for off.
type OffDuration time.Duration

func (d *OffDuration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.Value == "0" {
		*d = 0
		return nil
	}
	return n.Decode((*time.Duration)(d))
}

// CloseAfter is CloseReportedAfter with its default; 0 is off.
func (t Tasks) CloseAfter() time.Duration {
	if t.CloseReportedAfter == nil {
		return time.Hour
	}
	return time.Duration(*t.CloseReportedAfter)
}

func (t Tasks) validate() error {
	if d := t.CloseAfter(); d < 0 {
		return fmt.Errorf("tasks: close_reported_after %s: want a duration, or 0 for never", d)
	}
	return nil
}
