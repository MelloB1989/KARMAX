package api

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/toolscope"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

type anyTool struct {
	name string
	ran  *[]string
}

func (a anyTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: a.name, StartsNothing: true}
}

func (a anyTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	*a.ran = append(*a.ran, a.name)
	return tools.SuccessResult("three mails"), nil
}

// asked is where a message to KARMAX came from, made as the agent makes it.
func asked(chat, person string) memory.Source {
	return memory.SourceOf(bus.Event{Kind: bus.EventCommsMessage, Timestamp: time.Now(),
		Payload: map[string]any{"channel_type": "whatsapp", "channel_id": chat, "sender_id": person, "message_id": "m1"}})
}

// others is a server with one session, which answers whoever turn says, and the
// two ways it has to a tool: its own token, and a turn's grant.
type others struct {
	turn memory.Source
	ran  []string
	call func(name string, in map[string]any) (ran bool, answer string)
	with func(actor, name string, in map[string]any) (ran bool, answer string)
}

func newOthers(t *testing.T, r toolscope.Rules) *others {
	t.Helper()
	srv := newWorkerServer(t)
	toolscope.Set(r)
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig; toolscope.Set(toolscope.Rules{}) })
	o := &others{}
	executeAgentTool = func(_ context.Context, _ *agent.Agent, name string, _ map[string]any) (tools.ToolResult, error) {
		return anyTool{name, &o.ran}.Execute(nil, nil)
	}
	srv.SetSessionSource(func(string) memory.Source { return o.turn }, r.Memory)
	cred := sessiontoken.ForSession(workerTok, "main")
	o.call = func(name string, in map[string]any) (bool, string) {
		o.ran = nil
		w, _ := do(t, srv, "POST", "/api/tools/"+name, cred, in)
		return len(o.ran) == 1, w.Body.String()
	}
	o.with = func(actor, name string, in map[string]any) (bool, string) {
		o.ran = nil
		ctx := memory.WithSource(context.Background(), o.turn)
		if actor != "" {
			ctx = connectorkit.WithActor(ctx, actor)
		}
		token, end := karmahelper.OpenTurn(ctx, []tools.Tool{anyTool{name, &o.ran}})
		defer end()
		w, _ := do(t, srv, "POST", "/api/tools/"+name+"?turn="+token, cred, in)
		return len(o.ran) == 1, w.Body.String()
	}
	return o
}

// Colleagues ask "what is in Kestrel's mail today", in a direct chat and in a
// group, of the session that also works for Kestrel, the operator.
func TestAColleagueIsNotReadTheOperatorsMail(t *testing.T) {
	kestrel := asked("kestrel@example", "kestrel@example")
	kestrel.Operator = true // the agent says so of the operator in their own chat
	mail := map[string]map[string]any{"gmail.read": {"query": "newer_than:1d"}, "gmail.send": {"to": "x@example.com"}, "gcal.read": nil, "gcal.create": nil,
		"google": {"args": []any{"gmail", "ls"}}, "email.send": nil, "task.list": nil, "task.create": nil, "proposal.list": nil, "activity.recent": nil,
		"operator.whereabouts": nil, "github.read@work": nil, "shell.exec": {"command": "gog gmail ls"}, "profile.update": {"action": "write"}}
	turns := []struct {
		who   string
		from  memory.Source
		reads bool
	}{
		{"Kestrel", kestrel, true}, {"a colleague", asked("dana@example", "dana@example"), false},
		{"Kestrel again", kestrel, true}, {"a group", asked("team@g.example", "dana@example"), false},
		{"a loop", memory.Internal("loop"), true}, {"work of nobody", memory.Source{}, true},
		{"a mail that came in", memory.SourceOf(bus.WithConversation(bus.Event{Kind: "webhook.fired", Payload: map[string]any{"source": "gmail"}},
			bus.Conversation{Channel: "gmail", ID: "kestrel@example/t1", Person: "x@example.com"})), true},
	}
	for _, people := range []bool{true, false} {
		o := newOthers(t, toolscope.Rules{People: people, Memory: people})
		for _, turn := range turns {
			o.turn = turn.from
			for name, in := range mail {
				ran, answer := o.call(name, in)
				granted, said := o.with("", name, in)
				want := turn.reads || !people
				if ran != want || granted != want {
					t.Errorf("people %v, %s, %s: ran %v, granted %v, want %v", people, turn.who, name, ran, granted, want)
				}
				if !want && (!strings.Contains(answer, "does not answer the operator") || !strings.Contains(said, "does not answer the operator")) {
					t.Errorf("%s is not told why: %s / %s", turn.who, answer, said)
				}
			}
			for _, name := range []string{"comms.send", "memory.retrieve", "propose"} {
				if ran, answer := o.call(name, nil); !ran {
					t.Errorf("%s: %s: %s", turn.who, name, answer)
				}
			}
		}
	}
}

// A grant does not carry what cannot be cut to the chat past the memory rule.
func TestAGrantIsNoWayAroundTheMemoryRule(t *testing.T) {
	for _, holds := range []bool{true, false} {
		o := newOthers(t, toolscope.Rules{Memory: holds})
		for _, c := range []struct {
			from memory.Source
			tool string
			in   map[string]any
			runs bool
		}{
			{memory.Internal("app"), "profile_read", nil, true},
			{memory.Source{}, "whatsapp_search_messages", nil, true}, // a loop's turn
			{asked("dana@example", "dana"), "profile_read", nil, !holds},
			{asked("dana@example", "dana"), "whatsapp_search_messages", nil, !holds},
			{asked("dana@example", "dana"), "whatsapp.read", map[string]any{"chat": "ravi@example"}, !holds},
			{asked("dana@example", "dana"), "whatsapp.read", map[string]any{"chat": "dana@example"}, true},
			{asked("dana@example", "dana"), "gmail.read", nil, true}, // people are off
		} {
			o.turn = c.from
			if ran, answer := o.with("", c.tool, c.in); ran != c.runs {
				t.Errorf("holds %v: %s %v: ran %v: %s", holds, c.tool, c.in, ran, answer)
			}
		}
	}
}

// Only the operator's list lifts a refusal, for the tool or the account it names.
func TestTheOperatorLiftsARefusalInConfig(t *testing.T) {
	o := newOthers(t, toolscope.Rules{People: true, Memory: true, Config: toolscope.Config{
		Tools: []string{"cost.report", "profile_read", "github.issues@home"}, SharedAccounts: []string{"work", "Office@example.com"}}})
	o.turn = asked("team@g.example", "dana@example")
	office := func(args ...any) map[string]any { return map[string]any{"account": "office@example.com", "args": args} }
	for _, c := range []struct {
		tool, actor string
		in          map[string]any
		runs        bool
	}{
		{"cost.report", "", nil, true}, {"profile_read", "", nil, true}, {"chat_summaries", "", nil, false},
		{"github.issues@home", "", nil, true}, {"github.issues", "", nil, false}, {"github.read@home", "", nil, false},
		{"github.read@work", "", nil, true}, {"github.read@work", "", map[string]any{"account": "kestrel"}, false}, {"github.read", "", map[string]any{"account": "work"}, true},
		{"google", "", office("gmail", "ls"), true}, {"google", "", map[string]any{"args": []any{"gmail", "ls"}}, false},
		{"google", "", office("gmail", "ls", "--account", "kestrel@example.com"), false}, {"google", "", office("gmail", "ls", "--account=k"), false}, {"google", "", office("gmail", "ls", "-ja", "k"), false},
		{"google.mail.read", "", nil, false}, {"google.mail.read", "dana", nil, true}, // by dana's own sign-in
		{"mcp.something", "", nil, false},
	} {
		if ran, answer := o.with(c.actor, c.tool, c.in); ran != c.runs {
			t.Errorf("%s %v: ran %v, want %v: %s", c.tool, c.in, ran, c.runs, answer)
		}
	}
	if !slices.Contains(toolscope.Names(toolscope.OperatorData), "cost_report") {
		t.Error("cost.report is refused to nobody, so lifting it shows nothing")
	}
}
