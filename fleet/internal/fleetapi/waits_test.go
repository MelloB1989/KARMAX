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
