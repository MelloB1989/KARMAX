package agentchat

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

const blue = `{"question":"Which blue?","header":"Colour","choices":[{"label":"Navy","about":"as the logo","suggested":true,"why":"the shop has it"},{"label":"Sky"}]}`

func (r *rig) asksNow(id, q string) string {
	r.t.Helper()
	c, _ := r.Get(id)
	if c.Turn == nil {
		r.t.Fatal("no turn runs")
	}
	return r.call(r.t.Context(), nil, c, Call{Name: AskTool, Args: []string{q}})
}

func as(login string) Writer { return Writer{Login: login, Person: who.Person{Login: login}} }

func yes() error { return nil }

func TestAQuestionWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(2)
	if s := r.asksNow(id, blue); !strings.HasPrefix(s, "Asked.") {
		t.Fatal(s)
	}
	if s := r.asksNow(id, blue); !strings.HasPrefix(s, "Not asked") {
		t.Errorf("a second one in the turn: %s", s)
	}
	r.hosts["a1"].finish(ok("I need to know."))
	r.step(1)
	text := "I need to know.\n\nWhich blue?\n1. Navy: as the logo (suggested: the shop has it)\n2. Sky"
	r.want(id, fleetapi.ChatAsking, "one", text)
	c, _ := r.Get(id)
	m := r.last(id)
	if m.More.Said != "I need to know." || m.More.Asks == nil || m.More.Asks.ID != c.Asking.ID || c.Asking.Message != m.ID || !m.More.Asks.Questions[0].Options[0].Suggested {
		t.Errorf("filed %+v, asking %+v", m.More, c.Asking)
	}
	r.boot(r.DB, r.Dir) // it is still open after a restart
	r.want(id, fleetapi.ChatAsking, "one", text)
	q := c.Asking.ID
	for _, bad := range [][]fleetapi.ChatAnswerPart{{}, {{}}, {{Choices: []string{"Red"}}}, {{Choices: []string{"Navy", "Sky"}}}, {{Choices: []string{"Navy"}, Text: "x"}}} {
		if err := r.Answer(id, q, bad, as("ada"), r.now, yes); !errors.As(err, new(ErrAnswer)) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if err := r.Answer(id, "q-0", []fleetapi.ChatAnswerPart{{Text: "x"}}, as("ada"), r.now, yes); !errors.As(err, new(ErrAnswered)) {
		t.Errorf("another question: %v", err)
	}
	if err := r.Answer(id, q, []fleetapi.ChatAnswerPart{{Choices: []string{"Navy"}}}, as("ada"), r.now, yes); err != nil {
		t.Fatal(err)
	}
	if err := r.Answer(id, q, []fleetapi.ChatAnswerPart{{Choices: []string{"Sky"}}}, as("bob"), r.now, yes); !errors.As(err, new(ErrAnswered)) || !strings.Contains(err.Error(), "ada") || !strings.Contains(err.Error(), "Navy") {
		t.Errorf("a second answer: %v", err)
	}
	ms, _, _ := r.Messages(id, 0)
	if len(ms) != 3 || ms[1].More.Over == nil || !ms[1].More.Over.Answered || ms[1].More.Over.By.Login != "ada" || ms[1].More.Over.Answer != "Navy" || ms[2].More.Answers != q || ms[2].Text != "Navy" {
		t.Errorf("history: %+v", ms)
	}
	r.step(2)
	if got := r.hosts["a1"].finish(ok("Navy it is.")); len(got) != 1 || !strings.Contains(got[0], "Navy") {
		t.Errorf("the model is told %q", got)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", text, "Navy", "Navy it is.")
}

// A plain message is an answer, and a turn may say nothing but its question.
func TestAPlainMessageAnswers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(2)
	r.asksNow(id, blue)
	r.hosts["a1"].finish(Seen{State: "done", Quiet: true, Err: "claude ended with 0:"})
	r.step(1)
	r.want(id, fleetapi.ChatAsking, "one", "Which blue?\n1. Navy: as the logo (suggested: the shop has it)\n2. Sky")
	r.send(id, "neither,\n take green")
	c, _ := r.Get(id)
	if c.Asking != nil || c.Asked == nil || c.Asked.Answer != "neither, take green" {
		t.Errorf("after it: %+v %+v", c.Asking, c.Asked)
	}
}

// Where the call stands does not matter: all the turn's words stand above the question.
func TestTheWordsBesideAQuestion(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("Nine byte", 15<<10/9)
	call := used("t1", "mcp__fleet__ask", blue, "Asked.", false)
	for name, x := range map[string]struct{ said, last, want string }{
		"after":  {begins + call + begins + says(long), long, long},
		"before": {begins + says(long) + call, "", long},
		"both":   {begins + says("Before. ") + call + begins + says(long) + says(" sk-"), long + " sk-", "Before. \n\n" + long + " sk-"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.stoppable(madeUpKey + "\n\n" + x.said)
			id := r.open("ada", "one")
			r.step(2)
			r.asksNow(id, blue)
			end := ok(x.last)
			if x.last == "" {
				end = Seen{State: "done", Quiet: true, Err: "claude ended with 0:"}
			}
			r.hosts["a1"].finish(end)
			r.step(1)
			if m := r.last(id); m.More.Said != x.want || !strings.HasPrefix(m.Text, x.want+"\n\nWhich blue?") {
				t.Errorf("said %d bytes, want %d: …%q", len(m.More.Said), len(x.want), m.More.Said[max(0, len(m.More.Said)-20):])
			}
		})
	}
}

// What the person wrote before they saw the question is no answer to it.
func TestAQuestionThatIsPassedBy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(2)
	r.asksNow(id, blue)
	r.send(id, "two")
	r.hosts["a1"].finish(ok(""))
	r.step(1)
	ms, _, _ := r.Messages(id, 0)
	if c, _ := r.Get(id); c.Asking != nil || len(ms) != 3 || ms[2].More.Asks == nil || ms[2].More.Over == nil || ms[2].More.Over.Answered {
		t.Errorf("filed %+v", ms)
	}
}

func TestReadAsk(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		blue: "",
		`{"question":" ","choices":[{"label":"a"},{"label":"b"}]}`:                                                           "empty",
		`{"question":"q","choices":[{"label":"a"}]}`:                                                                         "1 choices",
		`{"question":"q","choices":[{"label":"a"},{"label":"A"}]}`:                                                           "the label of another",
		`{"question":"q","choices":[{"label":"a"},{"label":""}]}`:                                                            "no label",
		`{"question":"q","choices":[{"label":"a","suggested":true},{"label":"b","suggested":true}]}`:                         "more than one",
		`{"question":"q","choices":[{"label":"a","why":"x"},{"label":"b"}]}`:                                                 "why is for",
		`{"question":"q","choices":[{"label":"a","suggested":true,"why":"` + strings.Repeat("é", 161) + `"},{"label":"b"}]}`: "longer than 160",
		`[]`: "not understood",
	} {
		if _, err := readAsk(in); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
}

// mcp.sh hands a question on as it is, and other calls as before.
func TestTheCallOfAQuestion(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	i := strings.Index(mcp, "jq -c '{name: .params.name") + len("jq -c '")
	filter := mcp[i : i+strings.Index(mcp[i:], "'")]
	for in, want := range map[string]string{
		blue:                 `["` + strings.ReplaceAll(blue, `"`, `\"`) + `"]`,
		`{"args":["a","b"]}`: `["a","b"]`,
		`{}`:                 `[]`,
		`null`:               `[]`,
	} {
		c := exec.Command("jq", "-c", filter)
		c.Stdin = strings.NewReader(`{"params":{"name":"x","arguments":` + in + `}}`)
		out, err := c.Output()
		if err != nil || strings.TrimSpace(string(out)) != `{"name":"x","args":`+want+`}` {
			t.Errorf("%s: %s %v", in, out, err)
		}
	}
	list, brief := commandFiles((&Manager{}).withOwn(custom.Profile{}))
	var tools []map[string]any
	if err := json.Unmarshal([]byte(list), &tools); err != nil || len(tools) != 1 || tools[0]["name"] != AskTool || !strings.Contains(brief, "mcp__fleet__ask") || strings.Contains(brief, "Beside") {
		t.Errorf("%s %q %v", list, brief, err)
	}
}

// A question goes out by the tool's call: a secret in any of its texts stops it there.
func TestAQuestionShowsNoSecret(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Mask = func() (func(string) string, error) {
		return func(s string) string { return strings.ReplaceAll(s, "held-value", "(blank)") }, nil
	}
	id := r.open("ada", "one")
	r.step(2)
	c, _ := r.Get(id)
	r.mu.Lock()
	r.lent = map[string]lent{id: {turn: c.Turn.key(), keys: forms(`lent "quoted" words`)}}
	r.mu.Unlock()
	for _, secret := range []string{`lent \"quoted\" words`, "held-value"} {
		for _, at := range []string{"Which blue?", "Colour", "Navy", "as the logo", "the shop has it"} {
			if s := r.asksNow(id, strings.Replace(blue, at, secret, 1)); !strings.HasPrefix(s, "Not asked: it has a secret") {
				t.Errorf("%s for %q: %s", secret, at, s)
			}
		}
	}
	if c, _ := r.Get(id); c.Turn.Ask != nil {
		t.Errorf("it is asked: %+v", c.Turn.Ask)
	}
	if s := r.asksNow(id, blue); !strings.HasPrefix(s, "Asked.") {
		t.Errorf("without one: %s", s)
	}
}
