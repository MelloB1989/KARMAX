package main

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
)

func TestWorkRoutesCommand(t *testing.T) {
	answer := map[string]any{"routes": []workroute.Reviewed{{
		Route:      work.Route{ID: "rt_1", EventID: "e2", Chosen: "w_1", P: .91, How: work.Judged},
		EventTitle: "the lift again", Item: "w_1", ItemTitle: "the lift is broken",
		Links: []workroute.Linked{{Item: "w_2", P: .88, Title: "the stairs"}},
		Words: &workroute.Words{Event: workroute.Said{From: "Asha", Text: "it stopped\nagain"}, Item: []workroute.Said{{From: "Ravi", Text: "it is stuck"}}},
	}}}
	out, path, _, err := runWork(t, answer, "routes", "--unmarked", "--joins", "--words")
	if err != nil || path != "GET /api/work/routes" {
		t.Fatalf("%s %v", path, err)
	}
	for _, want := range []string{"rt_1", "e2", "w_1", "P=0.91", "the lift again", "the lift is broken", "w_2", "the stairs", "Asha: it stopped again", "Ravi: it is stuck"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	out, path, body, err := runWork(t, map[string]any{"id": "rt_1"}, "mark", "rt_1", "wrong")
	if err != nil || path != "POST /api/work/routes/mark" || body["id"] != "rt_1" || body["verdict"] != "wrong" || !strings.Contains(out, "wrong") {
		t.Errorf("%s %v %q %v", path, body, out, err)
	}
	if _, path, _, err := runWork(t, nil, "mark", "rt_1", "maybe"); err == nil || path != "" {
		t.Errorf("maybe was sent: %s %v", path, err)
	}
}
