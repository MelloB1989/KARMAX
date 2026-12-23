package runtime

import (
	"context"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Packs for KARMAX's own sessions, and the routes the operator's ask at. All
// of it does nothing until KARMAX_WORK and KARMAX_MEMORY_PACK are set.

// packWait bounds what a pack may add to a turn. A pack that takes longer is
// left out, and the turn is as it was without packs.
const packWait = 2 * time.Second

type packHost struct {
	mu sync.Mutex
	h  *pack.Handler
	// sent is the pack each session was last given and has not yet answered to.
	sent map[string]work.Receipt
	// own are the operator's own messages of late, oldest first.
	own []string
}

// watch notes which messages are the operator's own, from the event a turn is
// about to answer: afterwards only the chat is known, and a chat id proves
// neither who wrote in it nor who reads it. next is the hook it sits on.
func (p *packHost) watch(rt *KarmaxRuntime, next func(bus.Event) []tools.Tool) func(bus.Event) []tools.Tool {
	return func(evt bus.Event) []tools.Tool {
		if evt.Kind == bus.EventCommsMessage {
			keys := []string{ownRequest(evt.ID), ownMessage(memory.SourceOf(evt))}
			own := isOperatorTurn(evt, rt.operatorsChat) && evt.Payload[comms.PayloadAudience] == string(comms.AudienceDM)
			p.mu.Lock()
			// A later message under the same id is judged by itself.
			p.own = slices.DeleteFunc(p.own, func(k string) bool { return slices.Contains(keys, k) })
			if own {
				p.own = append(p.own, keys...)
				p.own = p.own[max(0, len(p.own)-1000):]
			}
			p.mu.Unlock()
		}
		return next(evt)
	}
}

func ownRequest(id string) string { return "request " + id }

// ownMessage is a message by its chat and id, "" when it has no id.
func ownMessage(s memory.Source) string {
	if s.Conversation == "" || s.MessageID == "" {
		return ""
	}
	return "message " + s.Conversation + " " + s.MessageID
}

func (p *packHost) isOwn(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return key != "" && slices.Contains(p.own, key)
}

// packHandler is what builds packs, nil while they are off.
func (rt *KarmaxRuntime) packHandler() *pack.Handler {
	mode := work.ModeFromEnv()
	if !pack.FromEnv() || mode == work.Off || rt.store == nil || rt.memory == nil {
		return nil
	}
	rt.packs.mu.Lock()
	defer rt.packs.mu.Unlock()
	if rt.packs.h == nil {
		svc := work.New(rt.store, work.Options{Mode: mode, Claims: work.ClaimsFromEnv(), Filter: safety.Mask, Log: rt.log})
		ns := defaultNamespace(rt.cfg)
		mem := rt.memory.For(ns, ns)
		if len(rt.cfg.Agents) > 0 {
			mem = rt.memory.For(rt.cfg.Agents[0].ID, ns)
		}
		rt.packs.h = &pack.Handler{Work: svc, Log: rt.log, Packs: pack.New(svc, mem, pack.Options{
			Rules: func() string {
				t := strings.TrimPrefix(operatorRules(hostDataDir(), rt.log), "## The operator's rules\n\n")
				return strings.TrimSpace(t)
			},
			About: func() string { return aboutOperator(mem) },
			Log:   rt.log})}
	}
	return rt.packs.h
}

// aboutOperator is the start of the operator's profile.
func aboutOperator(m *memory.Manager) string {
	sections, err := m.ProfileSections()
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, s := range sections {
		if body := strings.TrimSpace(s.Body); body != "" {
			b.WriteString(s.Title + ": " + body + "\n")
		}
	}
	return b.String()
}

// servePacks wires the two routes. They answer "off" while packs are.
func (rt *KarmaxRuntime) servePacks() {
	if rt.api == nil {
		return
	}
	route := func(serve func(*pack.Handler) http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			h := rt.packHandler()
			if h == nil {
				h = &pack.Handler{On: func() bool { return false }}
			}
			serve(h)(w, r)
		}
	}
	rt.api.SetWorkPack(route(func(h *pack.Handler) http.HandlerFunc { return h.ServePack }))
	rt.api.SetWorkRecall(route(func(h *pack.Handler) http.HandlerFunc { return h.ServeRecall }))
}

// packFor is the pack for one round of a session, "" when there is none.
func (rt *KarmaxRuntime) packFor(ctx context.Context, s pack.Session) string {
	h := rt.packHandler()
	if h == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, packWait)
	defer cancel()
	p, err := h.Give(ctx, s, "")
	if err != nil {
		rt.log.Warn("a session starts without its pack", zap.String("session", s.ID), zap.Error(err))
		return ""
	}
	rt.packs.mu.Lock()
	defer rt.packs.mu.Unlock()
	if rt.packs.sent == nil {
		rt.packs.sent = map[string]work.Receipt{}
	}
	rt.packs.sent[s.ID] = work.Receipt{Session: s.ID, Item: p.Item, Hash: p.Hash, State: pack.Given}
	return p.Text
}

// packArrived notes that a session answered a round that began with a pack.
func (rt *KarmaxRuntime) packArrived(session string) {
	rt.packs.mu.Lock()
	r, ok := rt.packs.sent[session]
	h := rt.packs.h
	delete(rt.packs.sent, session)
	rt.packs.mu.Unlock()
	if !ok || h == nil {
		return
	}
	if err := h.Work.AddReceipt(context.Background(), r); err != nil {
		rt.log.Warn("a pack's receipt could not be kept", zap.Error(err))
	}
}

// turnWithPack is an agent's turn with the pack of whoever it answers in
// front, and without what the turn says for the same purpose. Whose turn it is
// comes from the event that started it. When that is not known the turn stays
// as it is: a pack might tell somebody what is not theirs.
func (rt *KarmaxRuntime) turnWithPack(ctx context.Context, key, text string) string {
	src := memory.SourceFrom(ctx)
	if rt.packHandler() == nil || src.Conversation == "" && !src.Operator {
		return text
	}
	s := pack.Session{ID: key, Kind: work.Orchestrator, Boundary: src.Boundary, Item: src.Item, HasRules: true, HasAbout: true,
		AllCompanies: src.Operator && src.Conversation == ""}
	if src.Conversation == "" || rt.packs.isOwn(ownMessage(src)) {
		s.Asker = memory.Asker{Operator: true, Conversation: src.Conversation}
	} else {
		s.Asker = memory.Asker{Conversation: src.Conversation, Boundary: src.Boundary}
		if src.Person != "" {
			s.People = []string{src.Person}
		}
	}
	p := rt.packFor(ctx, s)
	if p == "" {
		return text
	}
	return p + withoutPacked(text, agent.TurnContextFrom(ctx), p, s.Asker.Operator)
}

// taskWithPack is a round of a task with its pack in front.
func (rt *KarmaxRuntime) taskWithPack(ctx context.Context, t store.Task, prompt string) string {
	if rt.packHandler() == nil {
		return prompt
	}
	s := pack.Session{ID: t.SessionKey, Kind: work.Task, Directory: t.Workdir, Refs: []work.Ref{{Kind: work.RefTask, Key: t.ID}},
		// A session under the data directory reads the shared brief, which has
		// the rules.
		HasRules: t.Workdir == "" || strings.HasPrefix(filepath.Clean(t.Workdir)+"/", hostDataDir()+"/")}
	if t.Workdir != "" {
		s.Remote, s.Branch = checkoutOf(ctx, t.Workdir)
	}
	conversation := ""
	if t.Target != "" {
		conversation = bus.Conversation{Channel: rt.channelType(t.ChannelID), ID: t.ChannelID + "/" + t.Target}.Key()
	}
	switch {
	case t.Target == "":
		// It reports to the app. That does not say the operator asked for it:
		// a turn that somebody else's message started makes tasks too.
		if !rt.askedInTheApp(t.RequestID) {
			return prompt
		}
		s.Asker.Operator = true
	case t.RequestID != "" && rt.packs.isOwn(ownRequest(t.RequestID)):
		s.Asker = memory.Asker{Operator: true, Conversation: conversation}
	default:
		s.Asker.Conversation = conversation
	}
	return rt.packFor(ctx, s) + prompt
}

// askedInTheApp reports a request the operator made in the app.
func (rt *KarmaxRuntime) askedInTheApp(request string) bool {
	if request == "" {
		return false
	}
	turn, ok, err := rt.store.AgentTurnByEvent(request)
	return err == nil && ok && turn.EventKind == agent.RequestChat
}

// channelType is the kind of channel a configured channel is.
func (rt *KarmaxRuntime) channelType(id string) string {
	for _, c := range rt.cfg.Comms.Channels {
		if c.ID == id {
			return c.Type
		}
	}
	return ""
}

// operatorsChat reports whether chat is one the operator is known to write in.
func (rt *KarmaxRuntime) operatorsChat(agentID, chat string) bool {
	a, ok := rt.agents.Get(agentID)
	// An agent told of no operator takes every chat for the operator's: one
	// that cannot exist shows it.
	return ok && chat != "" && a.IsOperatorChat(chat) && !a.IsOperatorChat("no chat has this id")
}

// checkoutOf is the remote and branch of a directory, "" for either not known.
func checkoutOf(ctx context.Context, dir string) (remote, branch string) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	git := func(args ...string) string {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	if remote = git("config", "--get", "remote.origin.url"); remote == "" {
		return "", ""
	}
	return remote, git("symbolic-ref", "--short", "-q", "HEAD")
}

// What a turn says that a pack says too: see internal/agent, which builds it.
const (
	headProfile   = "## Operator profile "
	headRecalled  = "## What memory already holds about this\n"
	headRetrieved = "## Retrieved Memory Context\n"
	headRecent    = "## Recent Context\n"
	endOfRecent   = "---\n\n## Current Task\n"
)

var reFactID = regexp.MustCompile(`\(id: ([^)\s]+)\)$`)

// withoutPacked is a turn less what p says already, or decides somebody may
// not be told. dyn is the part of the turn the agent built, at its start; the
// message itself is never touched.
func withoutPacked(text, dyn, p string, operator bool) string {
	msg, ok := strings.CutPrefix(text, dyn)
	if !ok {
		dyn, msg = "", text
	}
	if operator {
		at, end := section(dyn, headRecalled)
		var kept []string
		facts := 0
		for _, l := range strings.Split(dyn[at:end], "\n") {
			if strings.HasPrefix(l, "- ") {
				if m := reFactID.FindStringSubmatch(l); m != nil && strings.Contains(p, "(id: "+m[1]+")") {
					continue
				}
				facts++
			}
			kept = append(kept, l)
		}
		if facts == 0 {
			kept = nil
		}
		dyn = dyn[:at] + strings.Join(kept, "\n") + dyn[end:]
	} else {
		for _, h := range []string{headProfile, headRecalled, headRetrieved} {
			at, end := section(dyn, h)
			dyn = dyn[:at] + dyn[end:]
		}
	}
	// The newest memories of any kind. The operator keeps those the pack lacks.
	if at := strings.Index(msg, headRecent); at == 0 || at > 0 && msg[at-1] == '\n' {
		if n := strings.Index(msg[at:], endOfRecent); n >= 0 {
			recent := ""
			if operator {
				recent = lacking(msg[at:at+n+len("---\n\n")], p)
			}
			msg = msg[:at] + recent + msg[at+n+len("---\n\n"):]
		}
	}
	return dyn + msg
}

// lacking is the block of recent memories without those p holds, "" when it
// holds them all.
func lacking(block, p string) string {
	var kept []string
	facts := 0
	for _, e := range strings.Split(block, "\n\n") {
		if strings.HasPrefix(e, "[") {
			_, said, _ := strings.Cut(e, ": ")
			if r := []rune(strings.Join(strings.Fields(said), " ")); strings.Contains(p, string(r[:min(len(r), 80)])) {
				continue
			}
			facts++
		}
		kept = append(kept, e)
	}
	if facts == 0 {
		return ""
	}
	return strings.Join(kept, "\n\n")
}

// section is where the part of text under a heading begins and ends, both 0
// when it has none.
func section(text, heading string) (from, to int) {
	from = 0
	if !strings.HasPrefix(text, heading) {
		i := strings.Index(text, "\n"+heading)
		if i < 0 {
			return 0, 0
		}
		from = i + 1
	}
	if i := strings.Index(text[from+3:], "\n## "); i >= 0 {
		return from, from + 3 + i + 1
	}
	return from, len(text)
}
