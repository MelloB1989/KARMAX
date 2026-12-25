package agent

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	ghconn "github.com/MelloB1989/karmax/internal/connectors/github"
	googleconn "github.com/MelloB1989/karmax/internal/connectors/google"
	slackconn "github.com/MelloB1989/karmax/internal/connectors/slack"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

type otherSend struct {
	r     *laneRig
	name  string
	saves bool
}

func (g *otherSend) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: g.name} }
func (g *otherSend) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	err := g.r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "other-1", ChannelID: in["target"].(string), ChannelType: "whatsapp",
		SenderName: "me", Direction: "outbound", Content: in["content"].(string)})
	return tools.SuccessResult("ok"), err
}

// Another session (a delegation, a task) sends something while a turn that did
// nothing fails because the model is down: the turn's message must wait.
func TestAnotherSessionsSendIsNotTheFailedTurns(t *testing.T) {
	for _, name := range []string{"comms.send", "other.post"} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			r.failOn("") // the model is down
			release := r.session.hold()
			ana := posted("ana", "alpha")
			r.send(ana)
			r.waitTurns(1)
			time.Sleep(1100 * time.Millisecond)
			res, err := r.a.executeRecorded(context.Background(), &otherSend{r: r, name: name}, map[string]any{"channel_id": "wa", "target": "ben", "content": "Ben, it is merged."})
			if err != nil || res.IsError {
				t.Fatal(err, res)
			}
			release()
			time.Sleep(700 * time.Millisecond)
			if s := r.statuses([]bus.Event{ana}); s[store.TurnRunning] != 1 {
				t.Fatalf("ana's turn: %v, want it still open, waiting for the model", s)
			}
		})
	}
}

// realSend is one of the real sending tools, by its own manifest (and, for a
// tool that sends as the operator, its own type), writing what its path writes
// to the record of messages: an outbound row with nothing to say whose it is.
type realSend struct {
	tools.Tool
	r *laneRig
}

func (g realSend) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	return g.r.saveSend(in)
}

type realOperatorSend struct {
	*builtin.EmailTool
	r *laneRig
}

func (g realOperatorSend) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	return g.r.saveSend(in)
}

var sendRows atomic.Int64

func (r *laneRig) saveSend(in map[string]any) (tools.ToolResult, error) {
	err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprintf("sent-%d", sendRows.Add(1)), ChannelID: in["target"].(string),
		ChannelType: "whatsapp", SenderName: "me", Direction: "outbound", Content: in["content"].(string)})
	return tools.SuccessResult("ok"), err
}

// manifestOnly is a tool known here by its manifest alone.
type manifestOnly tools.ToolManifest

func (m manifestOnly) Manifest() tools.ToolManifest { return tools.ToolManifest(m) }
func (manifestOnly) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.SuccessResult("ok"), nil
}

// sendingTools are the real tools that send, as the runtime registers them,
// each writing its row through the rig.
func sendingTools(r *laneRig) []tools.Tool {
	all := googleacct.Tools(nil, nil, "", nil)
	all = append(all, &builtin.WhatsAppSendMediaTool{})
	for _, set := range [][]connectorkit.Tool{(&ghconn.Actor{}).Tools(), (&googleconn.Connector{}).Tools(), (&slackconn.Connector{}).Tools()} {
		for _, c := range set {
			// as runtime/githubsource.go registers a connector's tool
			all = append(all, manifestOnly{Name: c.Name, StartsNothing: c.StartsNothing, Description: c.Description, Parameters: c.Parameters})
		}
	}
	// Registered in internal/runtime, which this package cannot import:
	// known here by name.
	all = append(all, manifestOnly{Name: "slack.send_as_operator"}, manifestOnly{Name: "whatsapp_send_message"}, manifestOnly{Name: "comms.send"})
	out := []tools.Tool{realOperatorSend{&builtin.EmailTool{}, r}}
	for _, t := range all {
		if m := t.Manifest(); !m.ReadOnly && (comms.SendingTools[m.Name] || m.Name == "whatsapp.send_media") {
			out = append(out, realSend{t, r})
		}
	}
	return out
}

// With more sessions side by side, as the work switches have them, and with
// every real tool that sends: another session's send is never the failed turn's.
func TestNoRealToolsSendOfAnotherSessionIsTheFailedTurns(t *testing.T) {
	for _, work := range []bool{false, true} {
		t.Run(fmt.Sprintf("work %v", work), func(t *testing.T) {
			if work {
				t.Setenv("KARMAX_WORK", "on")
				t.Setenv("KARMAX_WORK_SESSIONS", "2")
			}
			r := laneAgent(t, "0s", nil)
			r.failOn("") // the model is down
			release := r.session.hold()
			ana := posted("ana", "alpha")
			r.send(ana)
			r.waitTurns(1)
			time.Sleep(1100 * time.Millisecond)
			sends := sendingTools(r)
			if len(sends) < 12 {
				t.Fatalf("only %d sending tools", len(sends))
			}
			var wg sync.WaitGroup
			for i, tl := range sends {
				wg.Add(1)
				go func() { // the sessions beside the turn, two at a time
					defer wg.Done()
					in := map[string]any{"channel_id": "wa", "target": fmt.Sprintf("p%d", i%2), "content": fmt.Sprintf("by %s", tl.Manifest().Name)}
					if res, err := r.a.executeRecorded(context.Background(), tl, in); err != nil || res.IsError {
						t.Error(tl.Manifest().Name, err, res)
					}
				}()
				if i%2 == 1 {
					wg.Wait()
				}
			}
			wg.Wait()
			release()
			time.Sleep(700 * time.Millisecond)
			if s := r.statuses([]bus.Event{ana}); s[store.TurnRunning] != 1 {
				t.Fatalf("ana's turn: %v, want it still open, waiting for the model", s)
			}
		})
	}
}

// The other way: a turn that sent by any tool, while other sessions sent
// beside it, and then failed, is not run again as if it had not.
func TestATurnsOwnSendByAnyToolIsItsOwn(t *testing.T) {
	r0 := laneAgent(t, "0s", nil)
	for _, tl := range sendingTools(r0) {
		name := tl.Manifest().Name
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_WORK", "on")
			t.Setenv("KARMAX_WORK_SESSIONS", "2")
			r := laneAgent(t, "0s", nil)
			var own tools.Tool
			for _, s := range sendingTools(r) {
				if s.Manifest().Name == name {
					own = s
				}
			}
			other := &otherSend{r: r, name: "other.post"}
			r.session.mu.Lock()
			r.session.during = func(string) {
				go func() {
					_, _ = r.a.executeRecorded(context.Background(), other, map[string]any{"target": "ben", "content": "Ben, it is merged."})
				}()
				if _, err := r.a.executeRecorded(r.inTurn(), own, map[string]any{"channel_id": "wa", "target": "ana", "content": "Ana, done."}); err != nil {
					t.Error(err)
				}
			}
			r.session.mu.Unlock()
			r.failOn("") // and then the model fails
			ana := posted("ana", "alpha")
			r.send(ana)
			eventually(t, "ana's turn closed", func() bool { return r.statuses([]bus.Event{ana})[store.TurnFailed] == 1 })
			if n := len(r.session.turns()); n != 1 {
				t.Fatalf("%d turns, want the one that sent", n)
			}
		})
	}
}
