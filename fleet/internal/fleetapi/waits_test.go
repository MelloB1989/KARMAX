package fleetapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBareWaitsTellNeitherWhomNorOnWhat(t *testing.T) {
	if (*Waits)(nil).Bare() != nil {
		t.Fatal("nothing became something")
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	w := &Waits{Why: WaitAsks, Since: at, Text: "asks ram@example.com", Of: "ram@example.com"}
	b, _ := json.Marshal(w.Bare())
	if strings.Contains(string(b), "ram") || !strings.Contains(string(b), `"why":"asks"`) {
		t.Fatalf("bare = %s", b)
	}
	w = &Waits{Why: WaitReported, Since: at, Text: "done, report not closed yet", Closes: at, Open: "job j1 of it is not done"}
	if got := *w.Bare(); got != (Waits{Why: WaitReported, Since: at, Text: w.Text}) {
		t.Fatalf("bare = %+v", got)
	}
}

func TestAReaderOfWaitsLearnsOnlyWhatIsTheirs(t *testing.T) {
	ram := func(who string) bool { return who == "ram@example.com" }
	asks := &Waits{Why: WaitAsks, Text: "asks pal@example.com", Of: "pal@example.com"}
	mine := &Waits{Why: WaitAsks, Text: "asks ram@example.com", Of: "ram@example.com"}
	open := &Waits{Why: WaitReported, Text: "done, report not closed yet", Open: "agent-05 asked it something", OpenBare: "somebody waits for its answer"}
	for name, c := range map[string]struct {
		w        *Waits
		r        WaitsReader
		of, open string
	}{
		"the operator, whom it asks":        {asks, WaitsReader{All: true}, "pal@example.com", ""},
		"the operator, why it is open":      {open, WaitsReader{All: true}, "", "agent-05 asked it something"},
		"who sees the task, whom it asks":   {asks, WaitsReader{Task: true, Own: ram}, "", ""},
		"who sees the task, why it is open": {open, WaitsReader{Task: true, Own: ram}, "", "somebody waits for its answer"},
		"the one it asks":                   {mine, WaitsReader{Task: true, Own: ram}, "ram@example.com", ""},
		"who sees the agent alone":          {mine, WaitsReader{Own: ram}, "", ""},
		"who sees the agent, open":          {open, WaitsReader{Own: ram}, "", ""},
	} {
		got := c.w.For(c.r)
		if got.Of != c.of || got.Open != c.open || (c.of == "" && strings.Contains(got.Text, "@")) {
			t.Errorf("%s: %+v", name, got)
		}
		if again := got.For(c.r); *again != *got {
			t.Errorf("%s: cut twice it is %+v", name, again)
		}
	}
}
