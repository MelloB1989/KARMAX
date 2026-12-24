package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/voice"
)

// The operator's open Claude Code sessions, reached from a call without going
// through the orchestrator: the voice sees what each is doing, reads a
// session's screen, and gives one a message. Only the operator's own calls
// have these tools: a message to a session is work done in the operator's name.

// desk is those sessions, as the fleet keeps them.
type desk interface {
	Sessions(ctx context.Context) ([]deskSession, error)
	// Screen is the last lines of a session's screen.
	Screen(ctx context.Context, name string, lines int) (string, error)
	// Tell gives a session's Claude Code a message from from.
	Tell(ctx context.Context, name, from, text string) error
}

type deskSession struct {
	Name      string `json:"name"`
	Label     string `json:"called,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	// Status is working, waiting (it asks the operator something) or idle; "" when no Claude Code runs in it.
	Status  string `json:"state,omitempty"`
	Dir     string `json:"where,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Title   string `json:"working_on,omitempty"`
	Needs   string `json:"needs,omitempty"`
	Running bool   `json:"-"`
}

// fleetDesk asks the fleet's own command line, which knows where the fleet is and who this machine is to it.
type fleetDesk struct{ bin string }

// newFleetDesk is the desk on this machine, or nil when the fleet's command is not installed.
func newFleetDesk() desk {
	bin, err := exec.LookPath("fleetctl")
	if err != nil {
		return nil
	}
	return &fleetDesk{bin: bin}
}

func (d *fleetDesk) run(ctx context.Context, args ...string) ([]byte, error) {
	out, err := safety.Command(ctx, d.bin, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "fleetctl:"))
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s", lastLine(msg))
	}
	return out, nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

func (d *fleetDesk) Sessions(ctx context.Context) ([]deskSession, error) {
	out, err := d.run(ctx, "sessions", "--json")
	if err != nil {
		return nil, err
	}
	return parseDesk(out)
}

// parseDesk reads the fleet's list of sessions.
func parseDesk(raw []byte) ([]deskSession, error) {
	var l struct {
		Workspaces []struct{ ID, Name string } `json:"workspaces"`
		Sessions   []struct {
			Name      string `json:"name"`
			Dir       string `json:"dir"`
			Running   bool   `json:"running"`
			Workspace string `json:"workspace"`
			Label     string `json:"label"`
			Title     string `json:"title"`
			Status    string `json:"status"`
			Cwd       string `json:"cwd"`
			Branch    string `json:"branch"`
			Note      *struct {
				Kind string `json:"kind"`
				Text string `json:"text"`
			} `json:"note"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("the fleet's answer could not be read: %w", err)
	}
	names := map[string]string{}
	for _, w := range l.Workspaces {
		names[w.ID] = w.Name
	}
	out := make([]deskSession, 0, len(l.Sessions))
	for _, s := range l.Sessions {
		ds := deskSession{Name: s.Name, Label: s.Label, Workspace: names[s.Workspace], Status: s.Status,
			Dir: s.Cwd, Branch: s.Branch, Title: s.Title, Running: s.Running}
		if ds.Dir == "" {
			ds.Dir = s.Dir
		}
		if s.Note != nil && s.Note.Kind == "needs" {
			ds.Needs = s.Note.Text
		}
		out = append(out, ds)
	}
	return out, nil
}

func (d *fleetDesk) Screen(ctx context.Context, name string, lines int) (string, error) {
	out, err := d.run(ctx, "sessions", "peek", "--lines", strconv.Itoa(lines), "--", name)
	return string(out), err
}

func (d *fleetDesk) Tell(ctx context.Context, name, from, text string) error {
	_, err := d.run(ctx, "sessions", "tell", "--from", from, "--", name, text)
	return err
}

// pickDeskSession is the session the caller meant: by its name, else the one
// session whose name, label, workspace or work the words match.
func pickDeskSession(all []deskSession, ref string) (deskSession, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if ref == "" {
		return deskSession{}, fmt.Errorf("say which session")
	}
	for _, s := range all {
		if strings.ToLower(s.Name) == ref {
			return s, nil
		}
	}
	var hits []deskSession
	for _, s := range all {
		for _, f := range []string{s.Name, s.Label, s.Workspace, s.Title} {
			if f != "" && strings.Contains(strings.ToLower(f), ref) {
				hits = append(hits, s)
				break
			}
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return deskSession{}, fmt.Errorf("no open session matches %q: sessions.list shows the ones there are", ref)
	}
	names := make([]string, 0, len(hits))
	for _, s := range hits {
		names = append(names, s.Name)
	}
	return deskSession{}, fmt.Errorf("%q could be several sessions (%s): pass one of those names", ref, strings.Join(names, ", "))
}

// spoken is what a session is called aloud: the operator's label for it, else its name.
func (s deskSession) spoken() string {
	if s.Label != "" {
		return s.Label
	}
	return s.Name
}

const (
	// deskLook bounds a look at the desk; a tell may wait on a session that is restarting.
	deskLook = 8 * time.Second
	deskTell = 3 * time.Minute
	// screenLines and screenChars bound how much of a screen the voice is given.
	screenLines = 60
	screenChars = 3000
	// answerPoll is how often a told session is looked at, answerSettle how long it has to start
	// on the message before quiet counts as its answer, and answerWait how long it is watched.
	answerPoll   = 1500 * time.Millisecond
	answerSettle = 30 * time.Second
	answerWait   = 5 * time.Minute
)

// voiceSessionTools are the three session tools of a call, nil without a desk.
func voiceSessionTools(b *voiceBrain, d desk, from string) []tools.Tool {
	if d == nil {
		return nil
	}
	out := []tools.Tool{&sessionListTool{d}, &sessionPeekTool{d}}
	// Without a name for the session to answer to, a message could not be answered.
	if from != "" {
		out = append(out, &sessionTellTool{brain: b, desk: d, from: from})
	}
	return out
}

type sessionListTool struct{ desk desk }

func (t *sessionListTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:     "sessions.list",
		ReadOnly: true,
		Description: "The operator's open Claude Code sessions right now: each one's name, what it is working on, where, " +
			"and whether it is working, idle, or waiting for the operator. Instant. Use it whenever they ask what their " +
			"sessions are doing or whether one is live.",
		Parameters: json.RawMessage(`{"type": "object", "properties": {}}`),
	}
}

func (t *sessionListTool) Execute(ctx context.Context, _ map[string]any) (tools.ToolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, deskLook)
	defer cancel()
	all, err := t.desk.Sessions(ctx)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("the sessions could not be read: %w", err)), nil
	}
	return tools.SuccessResult(map[string]any{
		"sessions": all,
		"note":     "say them the way a person would, by what each is working on; a name is only for the other session tools",
	}), nil
}

type sessionPeekTool struct{ desk desk }

func (t *sessionPeekTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:     "sessions.peek",
		ReadOnly: true,
		Description: "The end of one open session's screen, as it is now: what its Claude Code last said or is asking. " +
			"Use it to say what a session is up to, what it found, or what it wants from the operator.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"session": {"type": "string", "description": "The session's name, or words from what it is called or working on."}
			},
			"required": ["session"]
		}`),
	}
}

func (t *sessionPeekTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	ref, _ := input["session"].(string)
	ctx, cancel := context.WithTimeout(ctx, deskLook)
	defer cancel()
	all, err := t.desk.Sessions(ctx)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("the sessions could not be read: %w", err)), nil
	}
	s, err := pickDeskSession(all, ref)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	screen, err := t.desk.Screen(ctx, s.Name, screenLines)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("%s's screen could not be read: %w", s.Name, err)), nil
	}
	return tools.SuccessResult(map[string]any{
		"session": s,
		"screen":  screenTail(screen),
		"note":    "this is a terminal, not speech: say what matters in a sentence or two, and never read it out",
	}), nil
}

// screenTail is the end of a screen, without the blank lines a terminal pads it with.
func screenTail(screen string) string {
	var kept []string
	for _, line := range strings.Split(screen, "\n") {
		if line = strings.TrimRight(line, " \t\r"); line != "" {
			kept = append(kept, line)
		}
	}
	out := strings.Join(kept, "\n")
	if len(out) > screenChars {
		out = out[len(out)-screenChars:]
		if i := strings.IndexByte(out, '\n'); i >= 0 {
			out = out[i+1:]
		}
	}
	return out
}

// tellPreface says where a message to a session comes from, and how far to trust it: on a
// telephone line the operator is known by their number.
const tellPreface = "Said by the operator on a phone call with their voice assistant, which is passing it on. The caller is " +
	"known by the line they called on, so for anything that cannot be undone, get their written word first. The message: "

type sessionTellTool struct {
	brain *voiceBrain
	desk  desk
	// from is the name the session answers to: the orchestrator's.
	from string
	// poll and settle replace answerPoll and answerSettle in tests.
	poll, settle time.Duration
}

func (t *sessionTellTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "sessions.tell",
		Description: "Give one open session's Claude Code a message, in the operator's words: an instruction, a question, " +
			"an answer to what it is waiting on. It is delivered in the background while you keep talking, and you are " +
			"told when the session has answered. Say the message fully, with every detail the operator gave.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"session": {"type": "string", "description": "The session's name, or words from what it is called or working on."},
				"message": {"type": "string", "description": "What to tell it, complete and in plain words."}
			},
			"required": ["session", "message"]
		}`),
	}
}

func (t *sessionTellTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	ref, _ := input["session"].(string)
	message, _ := input["message"].(string)
	if message = strings.TrimSpace(message); message == "" {
		return tools.ErrorResult(fmt.Errorf("say what to tell it")), nil
	}
	b := t.brain
	if b.inFlight.Load() >= maxDelegations {
		return tools.ErrorResult(fmt.Errorf("too many things already running from this call; wait for one to finish")), nil
	}
	look, cancel := context.WithTimeout(ctx, deskLook)
	defer cancel()
	all, err := t.desk.Sessions(look)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("the sessions could not be read: %w", err)), nil
	}
	s, err := pickDeskSession(all, ref)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if s.Status == "" {
		return tools.ErrorResult(fmt.Errorf("%s has no Claude Code running in it to take a message", s.Name)), nil
	}
	b.inFlight.Add(1)
	go t.deliver(s, message)
	return tools.SuccessResult(map[string]any{
		"status": "being delivered to " + s.spoken(),
		"note":   "say you have sent it and will say when it answers; do not say what it will answer",
	}), nil
}

// deliver gives the session the message, waits for its answer and brings it into the call.
func (t *sessionTellTool) deliver(s deskSession, message string) {
	b := t.brain
	defer b.inFlight.Add(-1)
	defer b.track("a message to the session " + s.spoken())()
	ctx, cancel := context.WithTimeout(context.Background(), deskTell)
	err := t.desk.Tell(ctx, s.Name, t.from, tellPreface+message)
	cancel()
	if err != nil {
		b.log.Warn("voice: a message to a session did not go through", zap.String("session", s.Name), zap.Error(err))
		b.announce("I couldn't get that to "+s.spoken()+": "+speakableFor(err.Error(), b.tags), "")
		return
	}
	b.log.Info("voice: told a session", zap.String("session", s.Name))
	screen, state := t.awaitAnswer(s.Name)
	switch state {
	case answerNone:
		b.announce(s.spoken()+" has the message, but has not picked it up yet.", "")
		return
	case answerPending:
		b.announce(s.spoken()+" has the message, and is still working on it.", "")
		return
	}
	b.announce(s.spoken()+" has answered.",
		"The session "+s.spoken()+" was told: "+message+"\nIt has finished its turn. The end of its screen now reads:\n"+screenTail(screen))
}

// What a watch of a told session came to.
const (
	answerNone    = iota // it never started on the message
	answerPending        // it started, and was still at work when the watch ended
	answerGiven          // it worked and its turn is over: its screen is its answer
)

// awaitAnswer watches a told session until the turn it took the message up in is over, and
// returns its screen then. A session never seen at work has not answered, whatever its screen
// shows: that is what was there before.
func (t *sessionTellTool) awaitAnswer(name string) (string, int) {
	poll, settle := t.poll, t.settle
	if poll <= 0 {
		poll = answerPoll
	}
	if settle <= 0 {
		settle = answerSettle
	}
	start := time.Now()
	worked := false
	for time.Since(start) < answerWait {
		select {
		case <-t.brain.done:
			if worked {
				return "", answerPending
			}
			return "", answerNone
		case <-time.After(poll):
		}
		ctx, cancel := context.WithTimeout(context.Background(), deskLook)
		all, err := t.desk.Sessions(ctx)
		cancel()
		if err != nil {
			continue
		}
		status := ""
		for _, s := range all {
			if s.Name == name {
				status = s.Status
			}
		}
		switch {
		case status == "working":
			worked = true
		case worked:
			ctx, cancel := context.WithTimeout(context.Background(), deskLook)
			screen, err := t.desk.Screen(ctx, name, screenLines)
			cancel()
			if err != nil {
				return "", answerPending
			}
			return screen, answerGiven
		case time.Since(start) >= settle:
			return "", answerNone
		}
	}
	return "", answerPending
}

// announce says a line on the call and keeps what lies behind it for the turns that follow; after
// the call it goes to the operator's chat.
func (b *voiceBrain) announce(line, detail string) {
	b.noteTalk("assistant", line)
	b.runningMu.Lock()
	b.finished = append(b.finished, strings.TrimSpace(line+" "+detail))
	if len(b.finished) > keepFinished {
		b.finished = b.finished[len(b.finished)-keepFinished:]
	}
	b.runningMu.Unlock()
	select {
	case <-b.done:
		b.deliverAfter(line)
		return
	default:
	}
	select {
	case b.notices <- voice.Reply{Text: line}:
	case <-b.done:
		b.deliverAfter(line)
	case <-time.After(30 * time.Second):
		b.deliverAfter(line)
	}
}
