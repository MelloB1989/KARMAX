package reconcile

import (
	"testing"
	"time"
)

func TestAStandbySessionInTheOldVoiceIsReplacedAndNoOther(t *testing.T) {
	standby := State{Name: "agent-03", LastBusy: t0}
	for _, tc := range []struct {
		name   string
		st     State
		status string
		with   func(*Obs)
		want   bool
	}{
		{"standby", standby, "idle", nil, true},
		{"the voice is right", standby, "idle", func(o *Obs) { o.StaleVoice = false }, false},
		{"mid-turn", standby, "busy", nil, false},
		{"idle on a task", State{Name: "agent-03", Task: "T1", LastBusy: t0}, "idle", nil, false},
		{"a person is at the pane", standby, "idle", func(o *Obs) { o.Taken = "attached" }, false},
	} {
		o := obs(tc.status)
		o.Now, o.StaleVoice = t0.Add(5*time.Minute), true
		if tc.with != nil {
			tc.with(&o)
		}
		_, acts := Decide(th(), tc.st, o)
		r := has(acts, Rotate)
		if (r != nil) != tc.want || (r != nil && r.Reason != ReasonVoice) {
			t.Errorf("%s: acts = %v", tc.name, kinds(acts))
		}
	}
}
