package config

import (
	"strings"
	"testing"
	"time"
)

func TestCloseReportedAfterIsAnHourUnlessSaid(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"":                                     time.Hour,
		"tasks: {}\n":                          time.Hour,
		"tasks: {close_reported_after: 0}\n":   0,
		"tasks: {close_reported_after: 30m}\n": 30 * time.Minute,
	} {
		c, err := Parse([]byte(example + in))
		if err != nil || c.Tasks.CloseAfter() != want {
			t.Errorf("%q: %v, %v", in, c, err)
		}
	}
	if _, err := Parse([]byte(example + "tasks: {close_reported_after: -1m}\n")); err == nil || !strings.Contains(err.Error(), "close_reported_after") {
		t.Errorf("err = %v", err)
	}
}

func TestRemindLeadsIsOnUnlessSaid(t *testing.T) {
	for in, want := range map[string]bool{"": true, "tasks: {close_reported_after: 0}\n": true, "tasks: {remind_leads: false}\n": false} {
		if c, err := Parse([]byte(example + in)); err != nil || c.Tasks.RemindsLeads() != want {
			t.Errorf("%q: %v", in, err)
		}
	}
}
