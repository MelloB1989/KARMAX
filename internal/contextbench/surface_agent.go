package contextbench

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// offlineProvider names no provider, so a model call the agent makes on its
// own fails instead of reaching the network.
const offlineProvider = "contextbench-offline"

// capture is a Brain that records what it was given and answers with the
// case's recorded decision.
type capture struct {
	reply string
	mu    sync.Mutex
	got   []string
	turn  chan struct{}
}

func (b *capture) ProcessMessageWithheld(ctx context.Context, msg string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	b.mu.Lock()
	b.got = append(b.got, agent.TurnContextFrom(ctx)+"\n"+msg)
	b.mu.Unlock()
	select {
	case b.turn <- struct{}{}:
	default:
	}
	return b.reply, nil, nil
}

func (b *capture) SetTurnContext(s string) {
	b.mu.Lock()
	b.got = append(b.got, s)
	b.mu.Unlock()
}
func (b *capture) NeedsCompaction() bool             { return false }
func (b *capture) GetHistory() *models.AIChatHistory { return &models.AIChatHistory{} }
func (b *capture) SetHistory(models.AIChatHistory)   {}
func (b *capture) GetTotalTokens() int64             { return 0 }
func (b *capture) GetKeepRecent() int                { return 0 }
func (b *capture) ResetTokenCount()                  {}

func (b *capture) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.got, "\n")
}

// startAgent starts a fresh agent over the world's memory, thinking through a
// capturing brain. Fresh per case, so no case sees another's turn.
func startAgent(ctx context.Context, w *World, c Case) (*agent.Agent, *capture, error) {
	def := agent.AgentDef{ID: benchAgent, Name: benchAgent, Provider: offlineProvider, Model: "none",
		Memory: agent.AgentMemoryConfig{Enabled: true, Namespace: benchAgent}}
	a := agent.NewAgent(def, bus.NewLog(w.Store, store.DefaultWorkspace, w.log), w.Store, w.Org, nil, nil, w.log)
	reply := w.Set.Decisions[c.ID]
	if reply == "" {
		reply = DefaultDecision
	}
	b := &capture{reply: reply, turn: make(chan struct{}, 8)}
	a.SetHarnessBrain(b)
	a.SetScopes(w.Scopes)
	if op, ok := w.Set.person(w.Set.Operator); ok && op.Chat != "" {
		a.SetOperatorChats([]string{op.Chat})
	}
	if err := a.Start(ctx); err != nil {
		return nil, nil, err
	}
	return a, b, nil
}

func roleOf(w *World, c Case) string {
	if c.Role != "" {
		return c.Role
	}
	p, _ := w.Set.person(c.Asker)
	return p.Role
}

// OrchestratorSurface is the orchestrator's own turn: the agent's Chat, asked
// for the asker (the acting member, unless the asker is the operator).
type OrchestratorSurface struct{}

func (OrchestratorSurface) Name() string { return "orchestrator" }

func (OrchestratorSurface) Build(ctx context.Context, w *World, c Case) (string, error) {
	a, b, err := startAgent(ctx, w, c)
	if err != nil {
		return "", err
	}
	defer a.Stop()
	if _, err := a.Chat(asked(ctx, w, c), c.Question); err != nil {
		return "", err
	}
	return b.text(), nil
}

// ChatSurface is a reply in a chat: the question arrives as a message from
// the asker, in a direct chat or the case's group, and the agent's event turn
// builds the context.
type ChatSurface struct{}

func (ChatSurface) Name() string { return "chat" }

// chatTurnWait bounds how long a message may take to reach the brain.
const chatTurnWait = 10 * time.Second

func (ChatSurface) Build(ctx context.Context, w *World, c Case) (string, error) {
	a, b, err := startAgent(ctx, w, c)
	if err != nil {
		return "", err
	}
	defer a.Stop()
	if err := a.Send(message(w, c)); err != nil {
		return "", err
	}
	select {
	case <-b.turn:
	case <-time.After(chatTurnWait):
		return "", fmt.Errorf("no turn within %s", chatTurnWait)
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return b.text(), nil
}

// benchChannel is the channel of a case that names none.
const benchChannel = "whatsapp"

// message is a case's question as its channel would bring it.
func message(w *World, c Case) bus.Event {
	p, _ := w.Set.person(c.Asker)
	role := roleOf(w, c)
	chat, audience := p.Chat, comms.AudienceDM
	group := c.Audience != "" && c.Audience != "dm"
	if group {
		chat, audience = c.Audience, comms.AudienceGroup
	}
	channel := firstNonEmpty(c.Channel, benchChannel)
	// A channel knows only the operator's own account and everyone else.
	channelRole := string(identity.RoleContact)
	if role == RoleOperator {
		channelRole = string(identity.RoleOperator)
	}
	return bus.NewEvent(bus.EventCommsMessage, benchAgent, map[string]any{
		"sender_jid":         p.Chat,
		"sender_role":        channelRole,
		"sender_is_operator": role == RoleOperator,
		"sender_label":       p.ID,
		"message_id":         "contextbench-" + c.ID,
		"channel_id":         chat,
		"karmax_channel_id":  firstNonEmpty(c.Account, "bench"),
		"channel_type":       channel,
		"sender_id":          p.Chat,
		"sender_name":        p.ID,
		"content":            c.Question,
		"direction":          "inbound",
		"is_group":           group,

		comms.PayloadAudience: string(audience),
	})
}

// asked is ctx for work a case's question started: who asked and in which
// chat, as the turn that starts such work passes it on.
func asked(ctx context.Context, w *World, c Case) context.Context {
	src := memory.SourceOf(message(w, c))
	src.Operator = src.Direct && roleOf(w, c) == RoleOperator
	if roleOf(w, c) != RoleOperator {
		ctx = connectorkit.WithActor(ctx, c.Asker)
	}
	return memory.WithSource(ctx, src)
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
