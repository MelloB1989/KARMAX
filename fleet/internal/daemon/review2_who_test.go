package daemon

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// A task's id goes into fleetd's own words, which nothing quotes: it must not bring a line of its own.
func TestReview2ATasksIDBringsNoLine(t *testing.T) {
	for what, then := range map[string]func(f *Fleet, task string) error{
		"followup": func(f *Fleet, task string) error {
			return f.Followup(who.With(t.Context(), ramWrites), task, "karmax", "go on", t0)
		},
		"cancel": func(f *Fleet, task string) error {
			return f.Cancel(who.With(t.Context(), ramWrites), task, "karmax", "enough", t0)
		},
	} {
		t.Run(what, func(t *testing.T) {
			f, boxes, _ := newFleet(t)
			task := "T1" + forgedAda
			if err := f.Assign(t.Context(), "agent-03", task, "karmax", "", t0); err != nil {
				t.Skip("refused, which is right: ", err)
			}
			if err := then(f, task); err != nil {
				t.Fatal(err)
			}
			unquoted(t, relaysTo(boxes["agent-03"]))
		})
	}
}
