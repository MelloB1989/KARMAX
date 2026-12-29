package agentchat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// used is a tool's use and its result as Claude Code writes them, two seconds apart.
func used(id, name, in, out string, failed bool) string {
	o, _ := json.Marshal(out)
	f := ""
	if failed {
		f = `"is_error":true,`
	}
	return `{"type":"assistant","timestamp":"2026-01-02T03:04:05Z","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"` + name + `","input":` + in + `}]},"parent_tool_use_id":null}` + "\n" +
		`{"type":"user","timestamp":"2026-01-02T03:04:07Z","message":{"content":[{"type":"tool_result",` + f + `"tool_use_id":"` + id + `","content":` + string(o) + `}]},"parent_tool_use_id":null}` + "\n"
}

func TestWhatAnAnswerDidIsKept(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Mask = func() (func(string) string, error) {
		return func(s string) string { return strings.ReplaceAll(s, "held-value", "(blank)") }, nil
	}
	long := strings.Repeat("é", fleetapi.CallMost)
	r.stoppable("\n" + begins + used("t1", "Grep", `{"pattern":"round held-value","path":"web"}`, "web/price.go: held-value", false) +
		used("t2", "Read", `{"file_path":"web/none.go"}`, long, true) + begins + says("Here."))
	id := r.open("ada", "one")
	r.step(2)
	r.hosts["a1"].finish(ok("Here."))
	r.step(1)
	did := r.last(id).More.Did
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := []fleetapi.ToolCall{{ID: "t1", Name: "Grep", Title: "round (blank)", State: "ok", At: at, MS: 2000}, {ID: "t2", Name: "Read", Title: "web/none.go", State: "failed", At: at, MS: 2000}}
	if len(did) != 2 || did[0] != want[0] || did[1] != want[1] {
		t.Fatalf("did %+v", did)
	}
	c, err := r.Call(context.Background(), id, "t1")
	if err != nil || c.ToolCall != want[0] || strings.Contains(c.Input+c.Output, "held-value") || !strings.Contains(c.Input, "pattern") || !strings.Contains(c.Output, "price.go") {
		t.Errorf("%+v %v", c, err)
	}
	if c, err := r.Call(context.Background(), id, "t2"); err != nil || !c.OutputCut || c.InputCut || len(c.Output) > fleetapi.CallMost || !strings.HasPrefix(long, c.Output) || c.Output == "" {
		t.Errorf("a long one: %d bytes, cut %v, %v", len(c.Output), c.OutputCut, err)
	}
	other := r.open("bob", "one")
	for _, x := range [][2]string{{other, "t1"}, {id, "t9"}, {id, "../t1"}} {
		if _, err := r.Call(context.Background(), x[0], x[1]); !errors.Is(err, ledger.ErrNoCall) {
			t.Errorf("%q: %v", x, err)
		}
	}
	r.End(id, r.now)
	if err := r.Remove(id, r.now); err != nil {
		t.Fatal(err)
	}
	if c, err := r.DB.ChatCall(id, "t1"); c != nil || err != nil {
		t.Errorf("it outlives its chat: %+v %v", c, err)
	}
}

func TestACallWhileItRuns(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	whole := used("t1", "Bash", `{"command":"\n  make   all\nmore"}`, "built", false)
	h := r.stoppable("\n" + begins + whole[:strings.Index(whole, "\n")+1])
	id := r.open("ada", "one")
	r.step(2)
	if c, err := r.Call(context.Background(), id, "t1"); err != nil || c.State != fleetapi.CallStarted || c.Title != "make all" || c.MS != 0 || c.Output != "" {
		t.Errorf("%+v %v", c, err)
	}
	_ = h
	r.stop(id)
	if did := r.last(id).More.Did; len(did) != 1 || did[0].State != fleetapi.CallFailed {
		t.Errorf("of a stopped answer: %+v", did)
	}
}

func TestTheStreamTellsOfCalls(t *testing.T) {
	t.Parallel()
	shown, _ := heard("\n", begins, used("t1", "Bash", `{"command":"make"}`, "no", true))
	var states []string
	for _, x := range shown[len(shown)-1].Tools {
		states = append(states, x.State+" "+x.Call.State)
	}
	if strings.Join(states, ", ") != "running started, done failed" {
		t.Errorf("told %q", states)
	}
}

func TestCallTitles(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`{"file_path":"a b.go","old_string":"x"}`:        "a b.go",
		`{"args":["price","a 1"]}`:                       "price a 1",
		`{"todos":[1]}`:                                  "",
		`{"command":"` + strings.Repeat("y", 300) + `"}`: strings.Repeat("y", 199) + "…",
		`[]`: "",
	} {
		if c := PlainCall("t1", "X", json.RawMessage(in), time.Time{}, false, agentwatch.Blank); c.Title != want {
			t.Errorf("%s: %q", in, c.Title)
		}
	}
	if c := PlainCall("t1", "Bash", json.RawMessage(`{"command":"words of memory"}`), time.Time{}, true, agentwatch.Blank); strings.Contains(c.Title+c.Input, "words") {
		t.Errorf("shows %+v", c)
	}
	if s, _ := CallOutput(json.RawMessage(`[{"type":"text","text":"one"},{"type":"image"}]`), agentwatch.Blank); s != "one\n(image)" {
		t.Errorf("output %q", s)
	}
}

// The old field text is as clean as the new ones, and a file of secrets hides the title too.
func TestNoSecretInACallsWords(t *testing.T) {
	t.Parallel()
	shown, _ := heard("\n", begins, used("t1", "Bash", `{"command":"API_TOKEN=abcdefgh12345678 gh api user"}`, "", false))
	x := shown[len(shown)-1].Tools[0]
	if strings.Contains(x.Text+x.Call.Title, "abcdefgh12345678") || !strings.Contains(x.Text, "gh api user") {
		t.Errorf("told %q, %q", x.Text, x.Call.Title)
	}
	if c := PlainCall("t1", "Grep", json.RawMessage(`{"pattern":"hush-hush","path":"/home/op/.env"}`), time.Time{}, false, agentwatch.Blank); strings.Contains(c.Title+c.Input, "hush") {
		t.Errorf("of a file of secrets: %+v", c)
	}
	held := "held" + strings.Repeat("v", 60)
	mask := func(s string) string { return strings.ReplaceAll(s, held, "") }
	out, _ := json.Marshal(strings.Repeat(held, callLooks/len(held)) + strings.Repeat(" ", callLooks%len(held)/2) + held + "end")
	if s, cut := CallOutput(out, mask); strings.Contains(s, "held") || !cut {
		t.Errorf("a secret across the cut shows: %q", s)
	}
}
