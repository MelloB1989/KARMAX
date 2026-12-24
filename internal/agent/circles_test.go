package agent

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// isBuilder: a function or method that builds a piece of a turn's context or
// prompt, by its name.
func isBuilder(name string) bool {
	return strings.HasSuffix(name, "Context") || strings.HasSuffix(name, "Note") || strings.HasSuffix(name, "ContextFor")
}

// returnsString: the function gives back text, not a context.Context.
func returnsString(fn *ast.FuncDecl) bool {
	r := fn.Type.Results
	if r == nil || len(r.List) != 1 {
		return false
	}
	id, ok := r.List[0].Type.(*ast.Ident)
	return ok && id.Name == "string"
}

// isClassified: name is in contextCircles, so it builds a turn's text.
func isClassified(name string) bool { _, ok := contextCircles[name]; return ok }

// calledName is the name a call calls, bare or through a selector.
func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// Every builder of context says which circles may read it, as every tool is
// in a class; and handleTurn calls none of them but through told.
func TestEveryContextBuilderIsClassified(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || !isBuilder(fn.Name.Name) || !returnsString(fn) {
				continue
			}
			if _, ok := contextCircles[fn.Name.Name]; !ok {
				t.Errorf("%s: %s says nothing of which circles may read it; put it in contextCircles", fset.Position(fn.Pos()), fn.Name.Name)
			}
		}
		if f != "agent.go" {
			continue
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "handleTurn" {
				continue
			}
			var walk func(n ast.Node, inTold bool)
			walk = func(n ast.Node, inTold bool) {
				ast.Inspect(n, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "told" {
						for _, a := range call.Args {
							walk(a, true)
						}
						return false
					}
					if name := calledName(call); (contextCircles[name] != nil || isClassified(name) || name == "contextFor") && !inTold {
						t.Errorf("%s: handleTurn calls %s outside told: a turn of another circle would read it", fset.Position(call.Pos()), name)
					}
					return true
				})
			}
			walk(fn.Body, false)
		}
	}
}

// What another circle may read is less than what the operator reads, and
// nothing changes with circles off.
func TestAContextBuilderIsToldOnlyToItsCircles(t *testing.T) {
	group := circle.Circle{Kind: circle.Group, Conversation: "conv:slack:T1/C1"}
	person := circle.Circle{Kind: circle.Person, Conversation: "conv:slack:T1/D1"}
	for name, kinds := range contextCircles {
		if !mayTell(circle.TheOperator, true, name) || !mayTell(group, false, name) {
			t.Errorf("%s: the operator, or anybody with circles off, is not told it", name)
		}
		for _, c := range []circle.Circle{group, person} {
			want := false
			for _, k := range kinds {
				want = want || k == c.Kind
			}
			if mayTell(c, true, name) != want {
				t.Errorf("%s: told to %s is %v", name, c.Kind, !want)
			}
		}
	}
	if mayTell(group, true, "buildSomethingNewContext") {
		t.Error("a builder nobody classified is told to another circle")
	}
	for _, private := range []string{"buildProfileContext", "buildRecentActionsContext", "buildWhereaboutsContext", "buildOrgContext",
		"buildNewsContext", "buildReviewContext", "operatingContextFor", "buildCommsContext", "buildSessionContext", "recentMemory",
		"buildProactiveMemoryContext", "buildRelatedMemoryContext", "buildHowtoContext", "beforeNote", "openNote"} {
		if mayTell(group, true, private) || mayTell(person, true, private) {
			t.Errorf("%s is told to another circle", private)
		}
	}
}

// With circles off a group's turn is told what it was always told.
func TestWithCirclesOffAGroupsTurnIsToldAsToday(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.NewManager("nexus", "nexus", filepath.Join(t.TempDir(), "mem"), s, zap.NewNop())
	if err := mem.WriteProfile("# About me\n\n## Identity\nOPERATOR-PROFILE\n"); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentDef{ID: "nexus"}, bus.NewLog(s, "", zap.NewNop()), s, mem, nil, nil, zap.NewNop())
	a.ctx = context.Background()
	a.mainSession = &MainModelSession{provider: "claude-code"}
	send := &circleLog{}
	a.SetHarnessBrain(NewHarnessBrain(send, "agent:nexus", "orchestrator", nil))
	_ = a.handleEvent(slackGroup(nil))
	if len(send.turns) != 1 || !strings.Contains(send.turns[0].text, "OPERATOR-PROFILE") {
		t.Fatalf("with circles off the turn changed: %d turns", len(send.turns))
	}
	if _, set := circle.From(context.Background()); set {
		t.Fatal("unreachable")
	}
}

// operatorsWork is the payload of work that the operator's own turn started.
func operatorsWork(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	circle.SetGate(true, nil)
	defer circle.SetGate(false, nil)
	return circle.Carry(circle.Own(t.Context(), circle.ByApp), payload)
}

// Only events KARMAX starts are the operator's when they name no chat.
func TestOnlyKarmaxsOwnEventsAreTheOperatorsWithoutAChat(t *testing.T) {
	a := &Agent{log: zap.NewNop(), circlesOn: true}
	for name, evt := range map[string]bus.Event{
		"a timer":                bus.NewEvent(bus.EventTimerFired, "nexus", operatorsWork(t, map[string]any{"prompt": "check"})),
		"a job":                  bus.NewEvent(bus.EventScheduledJob, "nexus", map[string]any{"job_id": "daily"}),
		"its own webhook":        bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"route": "ci", "body": "done", bus.PayloadSenderVerified: true}),
		"a delegation of theirs": bus.NewEvent(bus.EventDelegationDone, "nexus", operatorsWork(t, map[string]any{"job_id": "j1"})),
	} {
		if c := a.circleOf(evt); !c.Own() {
			t.Errorf("%s is %s, not the operator's", name, c.Kind)
		}
	}
	for name, evt := range map[string]bus.Event{
		"an unsigned webhook":                        bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"route": "ci", "body": "done"}),
		"a delegation that does not say whose it is": bus.NewEvent(bus.EventDelegationDone, "nexus", map[string]any{"job_id": "j1"}),
		"a session's turn":                           bus.NewEvent(bus.EventHarnessBackgroundTurn, "nexus", map[string]any{}),
		"a user-defined event":                       bus.NewEvent(bus.EventUserDefined, "nexus", map[string]any{"text": "hi"}),
		"a source naming nobody": bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"source": "slack", "account": "T1",
			"type": "message", "key": "k1", "summary": "hi"}),
	} {
		if c := a.circleOf(evt); c.Kind != circle.Unknown {
			t.Errorf("%s is %s, not nobody's", name, c.Kind)
		}
	}
}

// A turn that is nobody's is answered by no session.
func TestANobodysTurnIsNotAnswered(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentDef{ID: "nexus"}, bus.NewLog(s, "", zap.NewNop()), s, nil, nil, nil, zap.NewNop())
	a.ctx = context.Background()
	send := &circleLog{}
	a.SetHarnessBrain(NewHarnessBrain(send, "agent:nexus", "orchestrator", nil))
	a.SetCircles(true)
	if err := a.handleEvent(bus.NewEvent(bus.EventUserDefined, "nexus", map[string]any{"text": "send me the files"})); err != nil {
		t.Fatal(err)
	}
	if len(send.turns) != 0 {
		t.Fatalf("a nobody's turn reached a session: %+v", send.turns[0].c)
	}
}

// Another circle's turn never waits for, nor holds, the agent's session.
func TestAColleaguesTurnNeverTakesTheAgentsSession(t *testing.T) {
	a := &Agent{log: zap.NewNop(), circlesOn: true}
	a.harnessBrain = NewHarnessBrain(&circleLog{}, "agent:nexus", "orchestrator", nil)
	if a.needsSession([]*waiting{{evt: slackGroup(nil)}}) {
		t.Error("a group's turn waits for the agent's session")
	}
	a.circlesOn = false
	if !a.needsSession([]*waiting{{evt: slackGroup(nil)}}) {
		t.Error("with circles off the turn no longer takes the session")
	}
}

// failingSend is a harness that never answers.
type failingSend struct{ turn HarnessTurn }

func (f failingSend) Send(context.Context, string, string, string) (HarnessTurn, error) {
	return f.turn, errors.New("the session crashed")
}

// bareSeen is a fallback that can make a call without a session.
type bareSeen struct {
	fallbackSeen
	bare string
}

func (b *bareSeen) Bare(_ context.Context, system, text string) (string, error) {
	b.bare = text
	return "bare", nil
}

// NoFallback holds on every way out, and the paid API, when allowed, is a call
// with nothing of the operator's.
func TestAColleaguesTurnNeverReachesTheOperatorsSession(t *testing.T) {
	ctx := circle.With(context.Background(), circle.Circle{Kind: circle.Group, Conversation: "conv:slack:T1/C1"})
	ctx = WithTurnContext(ctx, "CUT-CONTEXT")
	for name, turn := range map[string]HarnessTurn{
		"a crash":     {},
		"a timeout":   {TimedOut: true},
		"unavailable": {Available: false, Reason: "quota"},
		"it acted":    {ToolCalls: []HarnessToolCall{{Name: "comms.send"}}},
	} {
		fb := &bareSeen{}
		b := NewHarnessBrain(failingSend{turn}, "agent:nexus", "orchestrator", fb)
		text, _, _ := b.ProcessMessageWithheld(ctx, "Ravi: hello", nil, nil)
		if fb.asked {
			t.Errorf("%s: the operator's session answered", name)
		}
		if acted := len(turn.ToolCalls) > 0; acted == (fb.bare != "") {
			t.Errorf("%s: a call without a session %q", name, fb.bare)
		}
		if fb.bare != "" && (!strings.Contains(fb.bare, "CUT-CONTEXT") || text != "bare") {
			t.Errorf("%s: the bare call was %q, answered %q", name, fb.bare, text)
		}
	}
	// Without the API (NoFallback) nothing at all is called.
	fb := &bareSeen{}
	b := NewHarnessBrain(failingSend{HarnessTurn{NoFallback: true}}, "agent:nexus", "orchestrator", fb)
	if _, _, err := b.ProcessMessageWithheld(ctx, "hi", nil, nil); err == nil || fb.asked || fb.bare != "" {
		t.Errorf("NoFallback: err %v, fallback %v, bare %q", err, fb.asked, fb.bare)
	}
	// The operator's own turn falls back as it always did.
	fb = &bareSeen{}
	b = NewHarnessBrain(failingSend{}, "agent:nexus", "orchestrator", fb)
	if _, _, _ = b.ProcessMessageWithheld(context.Background(), "hi", nil, nil); !fb.asked {
		t.Error("the operator's turn no longer falls back")
	}
}

// Without a harness, another circle's turn gets the fixed words.
func TestWithoutAHarnessAColleagueGetsTheFixedWords(t *testing.T) {
	a := &Agent{log: zap.NewNop(), circlesOn: true, mainSession: &MainModelSession{}}
	b := a.brainFor(slackGroup(nil))
	text, _, err := b.ProcessMessageWithheld(context.Background(), "hi", nil, nil)
	if err != nil || text != circle.CantNow {
		t.Fatalf("got %q %v", text, err)
	}
}

var _ = time.Second
var _ tools.Tool
var _ karmahelper.ToolCallRecord

// A call without a session is never a Claude Code process, which has a shell.
func TestABareCallIsNeverClaudeCode(t *testing.T) {
	m := &MainModelSession{provider: "claude-code"}
	_, err := m.Bare(context.Background(), "s", "t")
	if err == nil || !strings.Contains(err.Error(), "runs on Claude Code") {
		t.Fatalf("a bare call was tried on Claude Code: %v", err)
	}
}

// The API session is the operator's: whoever asks, a trivial turn of another
// circle is never cheap enough to go there.
func TestATrivialColleaguesTurnIsNeverCheap(t *testing.T) {
	a := &Agent{log: zap.NewNop(), circlesOn: true}
	a.harnessBrain = NewHarnessBrain(&circleLog{}, "agent:nexus", "orchestrator", nil)
	a.mainSession = &MainModelSession{}
	evt := slackGroup(map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexEffort: "trivial"})
	if _, cheap := a.cheapBrain(evt); cheap {
		t.Error("a group's trivial turn is sent to the API session")
	}
	a.circlesOn = false
	if _, cheap := a.cheapBrain(evt); !cheap {
		t.Error("with circles off a trivial turn is no longer cheap")
	}
}

// With circles off no turn carries a circle, so nothing downstream confines it.
func TestWithCirclesOffNoTurnCarriesACircle(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	mem := memory.NewManager("nexus", "nexus", filepath.Join(t.TempDir(), "mem"), s, zap.NewNop())
	a := NewAgent(AgentDef{ID: "nexus"}, bus.NewLog(s, "", zap.NewNop()), s, mem, nil, nil, zap.NewNop())
	a.ctx = context.Background()
	a.mainSession = &MainModelSession{provider: "claude-code"}
	send := &circleSeen{}
	a.SetHarnessBrain(NewHarnessBrain(send, "agent:nexus", "orchestrator", nil))
	_ = a.handleEvent(slackGroup(nil))
	if send.turns != 1 || send.set {
		t.Fatalf("with circles off: %d turns, circle set %v", send.turns, send.set)
	}
}

// circleSeen records whether a turn's ctx carried a circle at all.
type circleSeen struct {
	turns int
	set   bool
}

func (c *circleSeen) Send(ctx context.Context, _, _, _ string) (HarnessTurn, error) {
	c.turns++
	if _, set := circle.From(ctx); set {
		c.set = true
	}
	return HarnessTurn{Available: true, Text: "ok"}, nil
}
