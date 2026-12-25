package agent

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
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
