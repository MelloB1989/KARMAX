package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/broker"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/loopinstall"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/wasmloop"
	"github.com/MelloB1989/karmax/internal/webhook"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Signed WASM loops, mounted as ordinary loops.
//
// Each one becomes a loopkit.Loop whose body instantiates its module, so it
// inherits durable runs, single-flight leases, retries and dead-lettering
// without the WASM tier knowing any of that exists — the same trick recipes
// use.

// startWasmLoops loads every verified loop from the lockfile and wires its
// triggers, returning the event kinds any of them listen on.
//
// Wiring the triggers here is the point. Registering a loop in loopkitLoops
// only makes `karmax loops run` able to find it by name — a scheduled loop also
// needs a scheduler job, and a webhook loop a route. Without that they load,
// report themselves loaded, and never fire, which reads exactly like working.
func (rt *KarmaxRuntime) startWasmLoops(ctx context.Context) map[bus.EventKind][]string {
	events := map[bus.EventKind][]string{}
	dir := wasmloop.Dir()
	in := &wasmloop.Installer{Dir: dir, Trust: rt.loopTrust()}

	entries, err := in.Installed()
	if err != nil {
		rt.log.Warn("could not read the loop lockfile", zap.Error(err))
		return events
	}
	if len(entries) == 0 {
		return events
	}

	// The operator's disabled list governs signed loops too. `loops disable`
	// wrote a workflow's name there and the listing showed it paused, while
	// this went on starting it from the lockfile's own Enabled alone.
	disabled := loopinstall.LoadDisabledLoops()
	for _, e := range entries {
		if !e.Enabled || disabled[e.Name] || rt.reservedLoop(e.Name) {
			continue
		}
		// Verified again on load, against the lockfile rather than only against
		// the file's own manifest — a wholesale replacement would otherwise be
		// self-consistent and pass.
		a, err := in.Load(e.Name)
		if err != nil {
			rt.log.Error("refusing to run an installed loop", zap.String("loop", e.Name), zap.Error(err))
			continue
		}
		// A compiled-in source now does this workflow's job; running both
		// would act on the same message twice. See nativeReplacements.
		if supersededByNative(e.Name, a.Manifest.Events, os.Getenv) {
			rt.log.Info("installed loop stands down for the compiled-in source that replaces it",
				zap.String("loop", e.Name), zap.String("switch", nativeReplacements[e.Name]+"=off runs it again"))
			continue
		}

		subject := broker.LoopSubject(e.Name)
		// The tier decides, rather than every loop being treated as reviewed.
		// Neither setting can walk around a grant — both are default-deny — but
		// a loop nobody vouched for should not be described as reviewed in the
		// audit trail its refusals land in.
		rt.broker.SetTrust(subject, brokerTrustFor(e.Tier))

		wk := &wasmKit{rt: rt, loop: e.Name}
		runner, err := wasmloop.NewRunner(ctx, a, wasmloop.Options{
			Namespace: rt.loopNamespace(),
			Kit:       wk,
			Grants:    rt.broker.For(subject),
			Log:       rt.log,
			CacheDir:  filepath.Join(dir, "cache"),
		})
		if err != nil {
			rt.log.Error("a loop would not load", zap.String("loop", e.Name), zap.Error(err))
			continue
		}
		rt.wasmRunners = append(rt.wasmRunners, runner)
		rt.providedMu.Lock()
		rt.wasmByName[e.Name] = runner
		rt.providedMu.Unlock()

		l := loopkit.Loop{
			Name:    e.Name,
			Webhook: a.Manifest.Webhook,
			Events:  a.Manifest.Events,
			Run: func(c context.Context, kit loopkit.Kit) error {
				return wk.runGuest(c, kit, runner.RunTriggered)
			},
		}
		if a.Manifest.Schedule != "" {
			l.Schedule = loopkit.Cron(a.Manifest.Schedule)
		}
		rt.loopkitLoops[e.Name] = l

		triggers := []string{"manual"}
		if a.Manifest.Schedule != "" {
			// The same job id shape the compiled-in loops use, so the existing
			// scheduled-job consumer dispatches it without knowing the tier.
			if err := rt.scheduler.AddJob(scheduler.ScheduledJob{
				ID: "loopkit:" + e.Name, Name: "loopkit:" + e.Name,
				Cron: a.Manifest.Schedule, AgentID: "",
				Payload: map[string]any{"loopkit": e.Name}, Enabled: true,
			}); err != nil {
				rt.log.Error("a signed loop declared a schedule that is not valid",
					zap.String("loop", e.Name), zap.String("schedule", a.Manifest.Schedule), zap.Error(err))
			} else {
				triggers = append(triggers, "schedule("+a.Manifest.Schedule+")")
			}
		}
		if a.Manifest.Webhook != "" {
			if err := rt.webhooks.AddRoute(webhook.WebhookRoute{
				Path: a.Manifest.Webhook, Method: "*", AgentID: "",
			}); err != nil {
				rt.log.Error("could not register a signed loop's webhook",
					zap.String("loop", e.Name), zap.String("route", a.Manifest.Webhook), zap.Error(err))
			} else {
				rt.loopWebhooks[a.Manifest.Webhook] = e.Name
				triggers = append(triggers, "webhook("+a.Manifest.Webhook+")")
			}
		}
		for _, ev := range a.Manifest.Events {
			if ev = strings.TrimSpace(ev); ev != "" {
				events[bus.EventKind(ev)] = append(events[bus.EventKind(ev)], e.Name)
				triggers = append(triggers, "event("+ev+")")
			}
		}

		fields := []zap.Field{
			zap.String("loop", e.Name), zap.String("version", e.Version),
			zap.String("trust", string(e.Tier)), zap.Strings("triggers", triggers),
			zap.Strings("host", a.Manifest.Host), zap.Strings("tools", a.Manifest.Tools),
		}
		if d := describeProvided(a.Manifest.Provides); d != "" {
			fields = append(fields, zap.String("provides", d))
		}
		rt.log.Info("signed loop loaded", fields...)
	}
	return events
}

// brokerTrustFor maps an artifact's tier to how the Broker treats it.
//
// Never Ungated. That tier exists for code compiled into the daemon, which
// already holds the daemon's authority; an installed artifact never does,
// however it was signed.
func brokerTrustFor(tier wasmloop.Tier) broker.Trust {
	if tier == wasmloop.TierRegistry {
		return broker.Registry
	}
	return broker.Community
}

// closeWasmLoops releases the runtimes on shutdown.
func (rt *KarmaxRuntime) closeWasmLoops(ctx context.Context) {
	for _, r := range rt.wasmRunners {
		_ = r.Close(ctx)
	}
	rt.wasmRunners = nil
	rt.providedMu.Lock()
	rt.wasmByName = map[string]*wasmloop.Runner{}
	rt.providedMu.Unlock()
}

// loopTrust is the operator's configuration for which publishers count.
func (rt *KarmaxRuntime) loopTrust() wasmloop.Trust {
	return wasmloop.LoadTrust(wasmloop.Dir())
}

func (rt *KarmaxRuntime) loopNamespace() string {
	if len(rt.cfg.Agents) > 0 && rt.cfg.Agents[0].Memory.Namespace != "" {
		return rt.cfg.Agents[0].Memory.Namespace
	}
	return rt.loopDefaultAgent
}

// wasmKit is what a module's host calls actually reach. Everything here is
// already gated by the Broker before it is invoked.
type wasmKit struct {
	rt   *KarmaxRuntime
	loop string
	// outbound counts messages, calls and posts this RUN has already put in
	// front of another human. Reset at run start; read when a run fails. The
	// count exists because retrying is only safe for work that has not
	// happened yet, and the host had no way to know the difference.
	outbound atomic.Int64

	// trigger is why the current run happened. Runs of one loop are
	// single-flight (a lease), so there is one at a time. Carried into every
	// kit built for the run, so a model call knows who sent the message behind
	// it — see loopidentity.go.
	trigMu  sync.Mutex
	trigger loopkit.Trigger

	// run is what the current run has settled about the request behind it
	// (loopask.go). Replaced at run start.
	run atomic.Pointer[loopRunState]

	// sends notes what the current run puts in front of people (loopsent.go).
	sends atomic.Pointer[runSends]

	// shown notes what the current run was shown. Replaced at run start.
	shown atomic.Pointer[memory.Turn]

	// of is the workflow's own kit, when this one is of a call of a tool that
	// the workflow provides.
	of *wasmKit
}

// ForTool is wasmloop.ToolKit.ForTool. What the tool was called with is
// somebody's, and the run that goes on meanwhile may have read nothing: the call
// has a state of its own, and settles both. What it sends counts with that run's still.
// What the call is shown, the run and the turn of ctx that called it were shown
// too, and what they were shown before or are meanwhile counts for the call.
func (w *wasmKit) ForTool(ctx context.Context) wasmloop.Kit {
	k := &wasmKit{rt: w.rt, loop: w.loop, of: w}
	run := &loopRunState{read: new(memory.Turn), of: w.run.Load()}
	run.saw()
	k.run.Store(run)
	caller, own := memory.TurnFrom(ctx), new(memory.Turn)
	if caller == nil { // nothing says what whoever wrote the input had read
		memory.Saw(memory.InTurn(ctx, own), memory.Source{})
	}
	k.shown.Store(memory.JoinTurns(own, w.shown.Load(), caller))
	return k
}

// whole is the kit that has the trigger and the sends of the current run.
func (w *wasmKit) whole() *wasmKit {
	if w.of != nil {
		return w.of
	}
	return w
}

// unsettled is loopRunState.refusal for what this kit does: of its own state, and
// of the run that goes on.
func (w *wasmKit) unsettled(what string) error {
	return cmp.Or(w.run.Load().refusal(what), w.whole().run.Load().refusal(what))
}

// runGuest is one run of the workflow: guest runs its module.
func (w *wasmKit) runGuest(c context.Context, kit loopkit.Kit, guest func(ctx context.Context, timeout time.Duration, kind string, payload map[string]any) error) error {
	// The kit carries WHY this run happened. Dropping it and calling
	// Run() meant every signed loop read its trigger as "manual"
	// with an empty payload — so an event-driven loop, which starts
	// by checking for "event", returned immediately on every real
	// message and logged nothing. It looked like a loop choosing
	// silence; it was a loop that never saw the message.
	t := kit.Trigger()
	kind := t.Kind
	if kind == "" {
		kind = loopkit.TriggerManual
	}
	w.outbound.Store(0)
	run := &loopRunState{read: new(memory.Turn)}
	if kind != loopkit.TriggerSchedule && kind != loopkit.TriggerManual || len(t.Payload) > 0 {
		run.saw() // what started it, say a run before it that read a chat, may have put it in the payload
	}
	w.run.Store(run)
	if k, ok := kit.(*loopKit); ok {
		w.sends.Store(k.sends)
	}
	w.shown.Store(new(memory.Turn))
	w.setTrigger(loopkit.Trigger{Kind: kind, Payload: t.Payload})
	err := guest(c, loopRunTimeout, kind, t.Payload)
	// What this run settled about its request ends with it: a host
	// call outside a run (a provided tool the agent invokes) is not
	// bound by it.
	w.run.Store(nil)
	w.sends.Store(nil)
	w.shown.Store(nil)
	// A failure after the run has already messaged somebody is not
	// retryable: the retry re-composes and re-sends. Observed as
	// "call Quinn until he responds" being carried out three
	// times across the retry ladder, each attempt worded
	// differently — the caller got three calls and the group three
	// progress reports, because a timeout at minute twelve threw
	// away the knowledge that minute one had already acted.
	if err != nil {
		if n := w.outbound.Load(); n > 0 {
			err = &partialWorkFailure{err: err, sends: int(n)}
		}
	}
	return err
}

// showsNothing are the calls of a module that show it nothing somebody wrote.
var showsNothing = map[string]bool{wasmloop.FnLog: true, wasmloop.FnRemember: true, wasmloop.FnNotify: true,
	wasmloop.FnTrigger: true, wasmloop.FnConfig: true, wasmloop.FnHostTool: true, wasmloop.FnPropose: true,
	wasmloop.FnRemind: true, wasmloop.FnShortSet: true, wasmloop.FnChatSave: true, wasmloop.FnRunLoop: true,
	wasmloop.FnShortForget: true, wasmloop.FnOperators: true, wasmloop.FnDecide: true}

// Calls is wasmloop.Watcher.Calls: any call but those may have shown the run
// something of somebody's.
func (w *wasmKit) Calls(name string) {
	if !showsNothing[name] {
		w.run.Load().saw()
	}
}

func (w *wasmKit) setTrigger(t loopkit.Trigger) {
	w.trigMu.Lock()
	w.trigger = t
	w.trigMu.Unlock()
}

func (w *wasmKit) currentTrigger() loopkit.Trigger {
	w = w.whole()
	w.trigMu.Lock()
	defer w.trigMu.Unlock()
	return w.trigger
}

// base is the run's kit without memory.
func (w *wasmKit) base() *loopKit {
	return &loopKit{
		loopName: w.loop, agentID: w.rt.loopDefaultAgent,
		namespace: w.rt.loopNamespace(), rt: w.rt,
		trigger: w.currentTrigger(),
		run:     w.run.Load(),
		sends:   w.whole().sends.Load(),
		shown:   w.shown.Load(),
	}
}

func (w *wasmKit) mem() *loopKit {
	k := w.base()
	k.mem = w.rt.memory.For(w.rt.loopDefaultAgent, w.rt.loopNamespace())
	return k
}

func (w *wasmKit) Recall(query string, limit int) ([]string, error) {
	return w.mem().Recall(query, limit)
}

func (w *wasmKit) Remember(fact string) error { return w.mem().Remember(fact) }

func (w *wasmKit) Notify(title, body string) error { return w.mem().Notify(title, body) }

// Ask puts the question to the agent, lending it whatever tools this workflow
// provides — the agent can call back into the workflow to answer.
func (w *wasmKit) Ask(ctx context.Context, prompt string) (string, error) {
	return w.mem().AskWithTools(ctx, prompt, w.rt.providedTools(w.loop))
}

func (w *wasmKit) HTTP(ctx context.Context, method, url string, headers map[string]string, body string) (string, int, error) {
	return w.mem().HTTP(ctx, method, url, headers, body)
}

func (w *wasmKit) Config(key string) string    { return w.mem().Config(key) }
func (w *wasmKit) HostTool(name string) string { return w.mem().HostTool(name) }

func (w *wasmKit) Harness(ctx context.Context, prompt string) (string, error) {
	return w.mem().Harness(ctx, prompt)
}

func (w *wasmKit) HarnessWith(ctx context.Context, spec loopkit.HarnessSpec) (loopkit.HarnessResult, error) {
	return w.mem().HarnessWith(ctx, spec)
}

func (w *wasmKit) HarnessForget(sessionID, workingDir string) error {
	return w.mem().HarnessForget(sessionID, workingDir)
}

// Gateway lends named host tools for one call, plus whatever this workflow
// itself provides.
func (w *wasmKit) Gateway(ctx context.Context, prompt string, lend ...string) (string, error) {
	var lent []loopkit.Tool
	for _, name := range lend {
		t, ok := w.rt.lendableTool(name)
		if !ok {
			w.rt.log.Warn("a loop asked to lend a tool the gateway may not hold (unknown, or one that sends)",
				zap.String("loop", w.loop), zap.String("tool", name))
			continue
		}
		lent = append(lent, t)
	}
	for _, t := range w.rt.providedTools(w.loop) {
		lent = append(lent, asLoopkitTool(t))
	}
	return w.mem().Gateway(ctx, prompt, lent...)
}

// asLoopkitTool adapts a tools.Tool for the gateway's lend list.
func asLoopkitTool(t tools.Tool) loopkit.Tool {
	m := t.Manifest()
	return loopkit.Tool{
		Name: m.Name, Description: m.Description, Schema: m.Parameters,
		Run: func(ctx context.Context, in map[string]any) (string, error) {
			res, err := tools.Run(ctx, t, in)
			if err != nil {
				return "", err
			}
			if res.IsError {
				return "", fmt.Errorf("%s", res.Error)
			}
			return renderToolOutput(res.Output), nil
		},
	}
}

func (w *wasmKit) Summarize(ctx context.Context, prompt string) (string, error) {
	return w.mem().Summarize(ctx, prompt)
}

func (w *wasmKit) Propose(title, summary, action string) error {
	return w.mem().Propose(title, summary, action)
}

func (w *wasmKit) Remind(title, due, notes string) error {
	return w.mem().Remind(title, due, notes)
}

// Tool calls one of KARMAX's tools on the guest's behalf.
//
// This is the whole of a loop's reach outside its sandbox. The gates ran before
// this was called — the signed manifest's tool list, then the Broker — so by
// here the only question left is whether the tool exists.
func (w *wasmKit) Tool(ctx context.Context, name string, input map[string]any) (string, error) {
	t, ok := w.rt.tools.Get(name)
	if !ok {
		return "", fmt.Errorf("no tool named %q", name)
	}
	came := func(error) {}
	if outboundTools[tools.CanonicalName(name)] {
		// One owner per request: once a task owns the run's request (or the
		// full agent gave up on it and the operator was told), this run says
		// nothing more in the chat it came from — no fallback answer, no
		// "they're away" note to the person who asked.
		trig := w.currentTrigger()
		if sendsTo(input, triggerChat(trig)) {
			if err := w.unsettled("sending into this chat"); err != nil {
				return "", err
			}
			// The operator's own message is never answered as if they were
			// someone else: a fallback built for third parties — "they're
			// away, I've let them know" — is refused here, whichever route of
			// whichever workflow reached it.
			if k := (&loopKit{rt: w.rt, agentID: w.rt.loopDefaultAgent, trigger: trig}); k.triggerFromOperator() {
				asked, _ := trig.Payload["content"].(string)
				if text := sendText(input); text != "" && w.rt.treatsOperatorAsOther(ctx, asked, text) {
					w.rt.log.Warn("refused a reply that treats the operator as someone else",
						zap.String("loop", w.loop), zap.String("chat", triggerChat(trig)))
					return "", fmt.Errorf("refused: the operator sent the message this answers, in this chat — " +
						"they are not away and need not be told about it; answer them, or say plainly what failed")
				}
			}
		}
		w.whole().outbound.Add(1)
		// Durable too: a crash after this must not replay the message into a
		// second, differently worded send (looptrigger.go).
		w.rt.markTriggerActed(w.loop, trig)
		if sends := w.whole().sends.Load(); sends != nil {
			came = sends.sending(toolSend(name, input))
			if strings.HasPrefix(comms.TurnOf(ctx), agent.WorkflowTurn) {
				ctx = comms.WithTurn(ctx, "") // noted here, so not again as the agent's
			}
		}
	}
	if input == nil {
		input = map[string]any{}
	}
	res, err := tools.Run((&loopKit{shown: w.shown.Load()}).ofTurn(ctx), t, input)
	if err != nil {
		came(err)
		return "", err
	}
	out := renderToolOutput(res.Output)
	if res.IsError {
		err = fmt.Errorf("%s", res.Error)
		if cause := res.Cause(); cause != nil {
			came(cause) // it says whether anything went; the words alone do not
			return out, err
		}
	}
	came(err)
	return out, err
}

// renderToolOutput flattens a tool result for a guest that wants text.
//
// A tool whose entire result is one string under "raw" or "output" returns that
// string unwrapped: a loop calling whatsapp.messages wants the JSON wacli
// printed, not that JSON nested one level deeper for it to dig out. Anything
// else is handed over as JSON unchanged.
func renderToolOutput(v any) string {
	switch out := v.(type) {
	case nil:
		return ""
	case string:
		return out
	case map[string]any:
		if len(out) == 1 {
			for _, key := range []string{"raw", "output"} {
				if s, ok := out[key].(string); ok {
					return s
				}
			}
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func (w *wasmKit) ShortSet(group, key, value string, ttlSeconds int) error {
	return w.mem().ShortSet(group, key, value, time.Duration(ttlSeconds)*time.Second)
}

func (w *wasmKit) ShortGet(group, key string) (string, bool, error) {
	return w.mem().ShortGet(group, key)
}

func (w *wasmKit) ShortAll(group string) ([]wasmloop.ShortMemory, error) {
	entries, err := w.mem().ShortAll(group)
	if err != nil {
		return nil, err
	}
	out := make([]wasmloop.ShortMemory, 0, len(entries))
	for _, e := range entries {
		out = append(out, wasmloop.ShortMemory{Key: e.Key, Value: e.Value})
	}
	return out, nil
}

func (w *wasmKit) ChatSummary(jid string) (*wasmloop.ChatSummary, error) {
	rec, err := w.mem().ChatSummary(jid)
	if err != nil || rec == nil {
		return nil, err
	}
	out := &wasmloop.ChatSummary{
		ChatJID: rec.ChatJID, ChatName: rec.ChatName, IsGroup: rec.IsGroup,
		Summary: rec.Summary, MessageCount: rec.MessageCount,
		OwnMessageCount: rec.OwnMessageCount, Status: rec.Status,
	}
	if !rec.LastMessageAt.IsZero() {
		out.LastMessageAt = rec.LastMessageAt.Unix()
	}
	if !rec.SummarizedAt.IsZero() {
		out.SummarizedAt = rec.SummarizedAt.Unix()
	}
	return out, nil
}

func (w *wasmKit) SaveChatSummary(c wasmloop.ChatSummary) error {
	rec := loopkit.ChatSummaryRecord{
		ChatJID: c.ChatJID, ChatName: c.ChatName, IsGroup: c.IsGroup, Summary: c.Summary,
		MessageCount: c.MessageCount, OwnMessageCount: c.OwnMessageCount, Status: c.Status,
	}
	if c.LastMessageAt > 0 {
		rec.LastMessageAt = time.Unix(c.LastMessageAt, 0)
	}
	if c.SummarizedAt > 0 {
		rec.SummarizedAt = time.Unix(c.SummarizedAt, 0)
	}
	return w.mem().SaveChatSummary(rec)
}

func (w *wasmKit) RunLoop(name string) error { return w.mem().RunLoop(name) }

func (w *wasmKit) ShortForget(group, key string) error {
	return w.mem().ShortForget(group, key)
}

// OperatorChats replaces the WHATSAPP_OPERATOR_CHATS lookup a compiled-in loop
// used to do for itself.
func (w *wasmKit) OperatorChats() []string { return builtin.OperatorChats() }

// runHostTool runs one host command with a bounded output.
//
// The output is returned even when the command fails, because for these tools
// the output IS the diagnosis: gog exits 4 and says which account is not
// authorized, and gchat-watch classifies that to tell the operator which
// command to run. Discarding it turned a specific, actionable message into "it
// failed" and left a dead integration with no explanation.
func runHostTool(ctx context.Context, bin string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := safety.Command(cctx, bin, args...).CombinedOutput()
	const max = 512 << 10
	if len(out) > max {
		out = out[:max]
	}
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w", filepath.Base(bin), args[0], err)
	}
	return string(out), nil
}

// lendableTool returns a host tool a loop may lend to the model for one call.
//
// Lent tools only read. A gateway call decides and drafts; what it drafts is
// sent by the loop, which knows where a message may go, through the gates every
// send passes. A gateway that could send for itself was a second sender with
// none of that: told to reply to a group message, it messaged the person
// directly, then answered "I sent them a short reply…" as the text to send,
// and the loop put that account of itself, meant for the operator, in the
// chat.
func (rt *KarmaxRuntime) lendableTool(name string) (loopkit.Tool, bool) {
	if outboundTools[tools.CanonicalName(name)] {
		return loopkit.Tool{}, false
	}
	switch name {
	case "wacli":
		return loopkit.Tool{
			Name: "wacli",
			Description: "Read-only WhatsApp CLI (wacli): messages, chats, resolve, contacts list|lookup, receipts, " +
				"media download, status. It cannot send: the message you want sent goes in your answer.",
			Schema: []byte(`{"type":"object","properties":{"args":{"type":"array","items":{"type":"string"},` +
				`"description":"e.g. [\"messages\",\"--chat\",\"<name>\",\"--limit\",\"15\"]"}},"required":["args"]}`),
			Run: func(ctx context.Context, in map[string]any) (string, error) {
				raw, _ := in["args"].([]any)
				args := make([]string, 0, len(raw))
				for _, a := range raw {
					if s, ok := a.(string); ok && strings.TrimSpace(s) != "" {
						args = append(args, s)
					}
				}
				if len(args) == 0 {
					return "", fmt.Errorf("args is required")
				}
				if !wacliReads(args) {
					return "", fmt.Errorf("wacli %s is not available here: this tool only reads. "+
						"Put the message you want sent in your answer and it is sent from there", args[0])
				}
				return runHostTool(ctx, lentWacli(), args...)
			},
		}, true
	}

	// Anything else a loop names is resolved from the registry.
	if t, ok := rt.tools.Get(name); ok {
		// A tool with a read-only copy is lent as that copy; acting stays with the loop's own code.
		if ro, ok := t.(interface{ ReadOnly() tools.Tool }); ok {
			t = ro.ReadOnly()
		}
		return asLoopkitTool(t), true
	}
	// memory.retrieve is not in the registry: it is built inside the agent,
	// wrapping that agent's own memory model, so the registry lookup above can
	// never find it. Every loop that asked was told "unknown tool" and ran
	// without memory, silently. The agent's bound instance is the real one —
	// and the only one that reads the right namespace.
	for _, a := range rt.agents.List() {
		if bound := a.NamedTools(name); len(bound) > 0 {
			return asLoopkitTool(bound[0]), true
		}
	}
	return loopkit.Tool{}, false
}

// lentWacli is the binary the lent wacli runs; a test points it at a fake, so a
// regression in the read-only guard can never act on the real account.
var lentWacli = hostpaths.Wacli

// wacliReadVerbs are the wacli commands that only read, with the subcommands
// that only read where a command also writes; nil allows any arguments.
var wacliReadVerbs = map[string][]string{
	"messages": nil, "chats": nil, "resolve": nil, "receipts": nil, "status": nil,
	"contacts": {"list", "lookup"},
	"media":    {"download"},
}

// wacliReads reports whether a wacli invocation only reads.
func wacliReads(args []string) bool {
	subs, ok := wacliReadVerbs[strings.ToLower(strings.TrimSpace(args[0]))]
	if !ok {
		return false
	}
	if subs == nil {
		return true
	}
	return len(args) > 1 && slices.Contains(subs, strings.ToLower(strings.TrimSpace(args[1])))
}

// outboundTools are the tools whose effect lands in front of another human —
// a message, a call, a public post. Canonical names.
var outboundTools = map[string]bool{
	"whatsapp_send_message": true, "whatsapp_bulk_send": true,
	"comms_send": true, "comms_escalate": true,
	"whatsapp_place_call": true, "call_start": true,
	"x_post": true, "linkedin_post": true, "instagram_post": true,
	// Google Chat messages, and calendar changes Google mails to the guests.
	"gchat_send": true, "gcal_respond": true, "gcal_reschedule": true, "gcal_create": true,
	// Email sent as the operator.
	"gmail_reply": true, "gmail_send": true,
}

// Session gives a signed loop the same long-lived harness conversation the
// recipe tier gets, keyed by whatever the workflow calls it.
func (w *wasmKit) Session(key, kind string) loopkit.SessionHandle {
	return w.mem().Session(key, kind)
}

func (w *wasmKit) SessionIn(key, kind, workdir, instructions string) loopkit.SessionHandle {
	return w.mem().SessionIn(key, kind, workdir, instructions)
}
