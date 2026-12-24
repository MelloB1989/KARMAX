package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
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
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Packs for the sessions of KARMAX's tasks, and the routes the operator's own
// sessions ask at. A pack changes nothing until KARMAX_WORK is on and
// KARMAX_MEMORY_PACK is set.
//
// An agent's turns get none. All of an agent's turns, whoever they answer,
// share one transcript, and what one of them is told the others can repeat. A
// task has a transcript of its own and answers one person.

// packWait bounds what a pack may add to a round. A pack that takes longer is
// left out, and the round is as it was without packs.
const packWait = 2 * time.Second

type packHost struct {
	mu  sync.Mutex
	rec *work.Engine
	h   *pack.Handler
	// told is the pack each session has, and sent the one it was given and has
	// not answered to yet.
	told map[string]toldPack
	sent map[string]givenPack
}

type givenPack struct {
	pack.Pack
	whole bool // not only what changed
}

type toldPack struct {
	transcript string // the conversation it was told in
	pack.Pack
}

// maxTold is how many sessions' packs are kept. One that is dropped is told
// the whole pack again.
const maxTold = 200

// workRecord is the record of live work, nil while KARMAX_WORK is off.
func (rt *KarmaxRuntime) workRecord() *work.Engine {
	mode := work.ModeFromEnv()
	if mode == work.Off || rt.store == nil {
		return nil
	}
	rt.packs.mu.Lock()
	defer rt.packs.mu.Unlock()
	if rt.packs.rec == nil {
		rt.packs.rec = work.New(rt.store, work.Options{Mode: mode, Claims: work.ClaimsFromEnv(), Filter: safety.Mask, Log: rt.log})
	}
	return rt.packs.rec
}

// packsOn: in shadow the record is kept and nobody is told of it.
func packsOn() bool { return pack.FromEnv() && work.ModeFromEnv() == work.On }

// packHandler is what builds packs, nil while they are off.
func (rt *KarmaxRuntime) packHandler() *pack.Handler {
	if !packsOn() || rt.memory == nil {
		return nil
	}
	rec := rt.workRecord()
	if rec == nil {
		return nil
	}
	rt.packs.mu.Lock()
	defer rt.packs.mu.Unlock()
	if rt.packs.h == nil {
		ns := defaultNamespace(rt.cfg)
		mem := rt.memory.For(ns, ns)
		if len(rt.cfg.Agents) > 0 {
			mem = rt.memory.For(rt.cfg.Agents[0].ID, ns)
		}
		rt.packs.h = &pack.Handler{Work: rec, On: packsOn, Log: rt.log, Packs: pack.New(rec, mem, pack.Options{Log: rt.log})}
	}
	return rt.packs.h
}

// serveWork wires the API to the record of live work, and the two routes for
// packs. They answer "off" while packs are.
func (rt *KarmaxRuntime) serveWork() {
	rec := rt.workRecord()
	if rt.api == nil || rec == nil {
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
	rt.api.SetWork(rec)
	rt.api.SetWorkPack(route(func(h *pack.Handler) http.HandlerFunc { return h.ServePack }))
	rt.api.SetWorkRecall(route(func(h *pack.Handler) http.HandlerFunc { return h.ServeRecall }))
}

// taskWithPack is a round of a task with what its session has yet to be told
// in front: the pack the first time, then only what changed.
func (rt *KarmaxRuntime) taskWithPack(ctx context.Context, t store.Task, prompt string) string {
	h := rt.packHandler()
	if h == nil || t.SessionKey != store.TaskSessionKey(t.ID) {
		return prompt // a session it shares is read by others too
	}
	asker, known := rt.taskAsker(t)
	if !known {
		return prompt
	}
	ctx, cancel := context.WithTimeout(ctx, packWait)
	defer cancel()
	s := pack.Session{ID: t.SessionKey, Kind: work.Task, Asker: asker, AllCompanies: t.Workdir == "", Directory: t.Workdir,
		Refs: []work.Ref{{Kind: work.RefTask, Key: t.ID}}}
	if t.Workdir != "" {
		s.Remote, s.Branch = checkoutOf(ctx, t.Workdir)
	}
	rt.packs.mu.Lock()
	was, told := rt.packs.told[s.ID]
	rt.packs.mu.Unlock()
	told = told && was.transcript == rt.transcriptOf(s.ID)
	have := ""
	if told {
		have = was.Hash
	}
	p, err := h.Give(ctx, s, have)
	if err != nil {
		rt.log.Warn("a task's round starts without its pack", zap.String("session", s.ID), zap.Error(err))
		return prompt
	}
	if p == nil {
		return prompt
	}
	rt.packs.mu.Lock()
	if rt.packs.sent == nil {
		rt.packs.sent, rt.packs.told = map[string]givenPack{}, map[string]toldPack{}
	}
	rt.packs.sent[s.ID] = givenPack{*p, !told}
	rt.packs.mu.Unlock()
	text := p.Text
	if told {
		text = pack.Diff(was.Pack, *p)
	}
	if text == "" {
		return prompt
	}
	return strings.TrimRight(text, "\n") + "\n\n" + prompt
}

// packArrived notes that a session answered a round that began with a pack.
func (rt *KarmaxRuntime) packArrived(session string) {
	in := rt.transcriptOf(session)
	rt.packs.mu.Lock()
	p, ok := rt.packs.sent[session]
	h := rt.packs.h
	delete(rt.packs.sent, session)
	if was, told := rt.packs.told[session]; told && was.transcript != in && !p.whole {
		// It started over in this round, which gave it only what had changed.
		delete(rt.packs.told, session)
	} else if ok && in != "" {
		for k := range rt.packs.told {
			if len(rt.packs.told) < maxTold {
				break
			}
			delete(rt.packs.told, k)
		}
		rt.packs.told[session] = toldPack{in, p.Pack}
	}
	rt.packs.mu.Unlock()
	if !ok || h == nil || p.Text == "" {
		return
	}
	if err := h.Work.AddReceipt(context.Background(), work.Receipt{Session: session, Item: p.Item, Hash: p.Hash, State: pack.Given}); err != nil {
		rt.log.Warn("a pack's receipt could not be kept", zap.Error(err))
	}
}

// transcriptOf is the conversation a session is in, "" for none. A session that
// starts over has forgotten what it was told.
func (rt *KarmaxRuntime) transcriptOf(session string) string {
	s, err := rt.store.GetHarnessSession(session)
	if err != nil || s == nil {
		return ""
	}
	return s.HarnessSessionID
}

// taskAsker is who a task answers, by the request it continues as the journal
// has it. Without one nobody is known to have asked: any turn can make a task,
// also one that a stranger's message started.
func (rt *KarmaxRuntime) taskAsker(t store.Task) (memory.Asker, bool) {
	nobody := memory.Asker{}
	if t.RequestID == "" {
		return nobody, false
	}
	turn, ok, err := rt.store.AgentTurnByEvent(t.RequestID)
	if err != nil || !ok {
		return nobody, false
	}
	if turn.EventKind == agent.RequestChat {
		req, err := agent.RequestFromJSON(turn.EventJSON)
		return memory.Asker{Operator: true}, err == nil && req.Operator && t.Target == ""
	}
	var evt bus.Event
	if turn.EventKind != string(bus.EventCommsMessage) || json.Unmarshal([]byte(turn.EventJSON), &evt) != nil {
		return nobody, false
	}
	src := memory.SourceOf(evt)
	if unverified, _ := evt.Payload[comms.PayloadSenderUnverified].(bool); unverified || src.Conversation == "" || src.Chat != t.Target {
		return nobody, false
	}
	asker := memory.Asker{Conversation: src.Conversation}
	if rt.operatorsChat(turn.AgentID, src.Chat) {
		// Theirs alone, or others read it too.
		asker.Operator = true
		return asker, evt.Payload[comms.PayloadAudience] == string(comms.AudienceDM)
	}
	return asker, true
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
		c := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		c.WaitDelay = 50 * time.Millisecond
		out, err := c.Output()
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
