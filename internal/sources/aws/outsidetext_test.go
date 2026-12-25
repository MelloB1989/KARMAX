package aws

import (
	"testing"
	"time"
)

func TestWhatAnOutsiderCouldHaveWrittenIsStrict(t *testing.T) {
	s, r, now := &Source{now: time.Now}, reader{account: "111122223333", region: "us-east-1", label: "acme"}, time.Now()
	to := Transition{Alarm: "queue-depth", At: now, From: "OK", To: "ALARM", Reason: "Threshold Crossed"}
	for name, c := range map[string]struct {
		alarm *Alarm
		want  bool
	}{
		"one metric":         {&Alarm{Name: "queue-depth", Metric: "Depth"}, true},
		"composite":          {&Alarm{Name: "queue-depth", Composite: true, Rule: "ALARM(a)"}, true},
		"metric math":        {&Alarm{Name: "queue-depth", Expressions: []string{"e1 = m1/m2"}}, true},
		"a query by group":   {&Alarm{Name: "queue-depth", Expressions: []string{"q = SELECT MAX(Depth) FROM Acme group  by Tenant"}}, false},
		"an alarm not found": {nil, false},
	} {
		if got := s.alarmEvent(r, to, c.alarm, true).NoOutsideText; got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if s.anomalyEvent(r, Anomaly{ID: "a", Dimension: "tenant$Dana"}, now).NoOutsideText {
		t.Error("a cost tag's value is taken as nobody outside's")
	}
	if !s.budgetEvent(r, Budget{Name: "monthly", Unit: "USD"}, BudgetNotification{Type: "ACTUAL"}, now).NoOutsideText {
		t.Error("a budget is strict")
	}
}
