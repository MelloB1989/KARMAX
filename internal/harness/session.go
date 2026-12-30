package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/google/uuid"
)

// Session is one live conversation with a harness process.
//
// Exactly one turn may be in flight at a time. The protocol carries no request
// ids, so two overlapping sends would interleave their events on one stdout and
// neither could be attributed — the mutex is what makes a turn parseable, not
// merely what makes it tidy.
type Session struct {
	// Confine, when set, is a session of another circle (confine.go). Fixed
	// for its life: a session is confined from its first turn or never.
	Confine *Confine
	Key     string
	Kind    string
	ID      string // the CLI's session uuid, for --resume
	Model   string
	// Pinned says Model was asked for by a turn rather than chosen by policy,
	// so a later turn that asks for no model knows to go back to the default.
	Pinned bool
	// Effort is the CLI's --effort level (low|medium|high|xhigh|max). Fixed at
	// spawn exactly like Model — the CLI reads it once, on the way up, and a
	// running process cannot be told to think harder mid-turn.
	Effort string
	// Thinking is fixed when the process spawns, so like Model it takes
	// effect on a new session or on the next resume — never mid-conversation.
	Thinking bool
	// MCPConfig is threaded from Options the same way Model and Thinking are,
	// taking effect on the next spawn.
	MCPConfig string
	// OnlyMCPConfig is Config.OnlyMCPConfig, fixed at spawn: when set, the
	// session runs these MCP servers (plus MCPConfig's) and no others.
	OnlyMCPConfig string
	// MemoryServer is Config.MemoryServer, fixed at spawn like OnlyMCPConfig.
	MemoryServer string
	// SystemPrompt is passed as --append-system-prompt, fixed at spawn like
	// the rest. It is part of the process, so a changed value needs a respawn
	// (needsRespawn); --resume keeps the transcript, not the old prompt.
	SystemPrompt string
	// Name and Launch come from the kind's policy, fixed at spawn.
	Name   string
	Launch []string
	// InheritMCP comes from the kind's policy: false spawns with
	// --strict-mcp-config, so only MCPConfig's servers start.
	InheritMCP bool
	// Ephemeral comes from the kind's policy: such a session writes no transcript.
	Ephemeral bool
	// resumed says the process was started with --resume.
	resumed bool
	// InheritUserConfig comes from the kind's policy: false spawns with
	// --setting-sources project,local, so nothing of the operator's own
	// Claude Code config loads. Settings, PluginDirs and SkillsDir are what
	// the session gets instead (customise), all fixed at spawn.
	InheritUserConfig bool
	// Limit is the argv prefix that holds the process to the supervisor's
	// CPU and memory limits, outside Launch; nil runs it unlimited. Unit is
	// the scope unit it runs in, stopped by stopUnit when the session
	// closes: the scope is outside the daemon's cgroup.
	Limit    []string
	Unit     string
	stopUnit func(string)
	// stderr keeps the last of what the process said there.
	stderr     *tailBuffer
	Settings   string // --settings JSON, "" for none
	PluginDirs []string
	SkillsDir  string // --add-dir holding .claude/skills

	cmd    *exec.Cmd
	stdin  *bufio.Writer
	pipe   io.WriteCloser // stdin's own end, closed by Close to send EOF
	events chan event
	closed chan struct{}
	// exited is closed once the process has been reaped. Signal-0 liveness is
	// not enough on its own: a killed process that nobody has waited on is a
	// zombie, and the kernel still answers "yes, that pid is yours" — so a
	// crashed session looked healthy and the next write hit a dead pipe.
	exited chan struct{}

	// slot holds the one turn in flight (see Send). A channel rather than a
	// mutex so a caller waiting for it can give up when its time does.
	slot chan struct{}
	once sync.Once

	// writeMu guards stdin specifically — separate from slot, which Send holds
	// for an entire turn (routinely minutes). Close must be able to flush
	// and interrupt without waiting out whatever turn is currently running,
	// so it cannot take slot; but Close's own Flush and Send's Write+Flush
	// both call methods on the same *bufio.Writer, which is not safe for
	// concurrent use on its own. writeMu is held only around those two brief
	// operations — never across a whole turn — so Close stays non-blocking
	// while the writer itself is never touched by two goroutines at once.
	writeMu sync.Mutex

	// route is how the reader hands events out. A Send that is waiting gets
	// them; otherwise they are a turn the session started by itself — another
	// session's message arriving while this one was idle — and are assembled
	// here and given to onBackground. Without this, such a turn filled the
	// event buffer with nobody reading it, stalled the process, and its result
	// was handed to the next caller as their reply.
	route   sync.Mutex
	waiting bool            // a Send's turn is on, and its result has not come
	written bool            // that turn is written, or just about to be: what comes is its own, but see line
	asked   context.Context // that Send's; see turnContext
	// line is the id of the written line that the process has not said it took
	// up, "" for none; names, that this process says so. Until it does, a turn it
	// begins is its own. owed is the turn of a line whose caller left before that.
	line      string
	writtenAt time.Time
	names     bool
	owed      *bgTurn
	// keepsApart reports that what a turn may be told depends on whom it is for,
	// and left is who the turns were for that may have left something running in
	// this process. See leftovers.
	keepsApart func() bool
	left       []memory.Asker
	endedJobs  int // background commands of the run before that ended with it, until the next turn is told
	// fresh: it has no transcript, and no turn was told Options.Past yet.
	fresh    atomic.Bool
	leftJobs int     // of what they left, the shell commands started in the background
	bg       *bgTurn // an unsolicited (or abandoned) turn in progress
	after    aftermath
	prelude  []event // housekeeping lines seen between turns
	// onBackground hears a finished background turn, with the OnLate of the
	// caller that gave up on it when it is the rest of one (nil otherwise).
	// Set before spawn; nil drops background turns.
	onBackground func(t Turn, claim func(Turn))
	// onStep hears when a turn is written (sinceWrite 0, own false), and when the
	// session begins one of its own: how long after a line it has not taken up
	// yet, below 0 for none. Set before spawn; may be nil. It must not block.
	onStep func(own bool, sinceWrite time.Duration)
	// ended: the process's output is over, so no background turn can open.
	ended bool

	// busy is true while a turn is in flight.
	//
	// Needed because the only other signal of activity is the stored
	// LastActivityAt, which is written when a turn FINISHES. A session part-way
	// through a long piece of work therefore looks like the least recently used
	// one in the table, and both the eviction and the idle reaper would close
	// it — which is exactly what "harness exited mid-turn" was.
	busy atomic.Bool
	// claims counts the callers that were handed this session and whose turn on
	// it is not over: the one that runs, and those in line behind it.
	claims atomic.Int32

	// reportedCost is the process's running total_cost_usd as of its last
	// result. The CLI reports that total, not the turn's own cost, so each
	// turn is charged the difference (turnCost).
	costMu       sync.Mutex
	reportedCost float64
}

// turnCost is what a turn added, given the process's running total at its
// end. Charging the total itself counted every earlier turn again, so a
// session's recorded cost grew with the square of its turns.
func (s *Session) turnCost(total float64) float64 {
	s.costMu.Lock()
	defer s.costMu.Unlock()
	d := total - s.reportedCost
	if d < 0 {
		d = total // a total that went down started counting again
	}
	s.reportedCost = total
	return d
}

// extraArgs returns the flags granting the tools in opt, for when MCPConfig
// is set.
func extraArgs(opt Options) []string {
	var args []string
	if opt.MCPConfig != "" {
		args = append(args, "--mcp-config", opt.MCPConfig)
	}
	if opt.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", opt.SystemPrompt)
	}
	return args
}

// spawnArgs assembles the CLI's argument list.
//
// Split out of spawn so ordering can be tested without starting a process.
func spawnArgs(s *Session, resume bool, fallbackModel string) []string {
	if s.Confine != nil {
		return confinedArgs(s, resume, fallbackModel)
	}
	args := []string{
		"--print",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose", // stream-json emits nothing without it
		"--dangerously-skip-permissions",
		// Without this, text arrives per completed block; with it, per token.
		// The chat is the only caller that shows text as it lands.
		"--include-partial-messages",
	}
	if resume {
		args = append(args, "--resume", s.ID)
	} else {
		args = append(args, "--session-id", s.ID)
	}
	if s.Ephemeral {
		args = append(args, "--no-session-persistence")
	}
	if s.Model != "" {
		args = append(args, "--model", s.Model)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	if s.Name != "" {
		args = append(args, "--name", s.Name)
	}
	// The CLI's own degradation, one layer below the breaker's. The breaker
	// acts on the account's published quota between turns; this catches a
	// single model being overloaded DURING one, where there is nothing for
	// KARMAX to observe and react to in time.
	if fallbackModel != "" && fallbackModel != s.Model {
		args = append(args, "--fallback-model", fallbackModel)
	}
	// None of the operator's own Claude Code config (~/.claude: plugins,
	// skills, hooks, settings), only the workdir's project config and what
	// KARMAX allowlisted. Before the MCP flags: --add-dir is variadic too.
	if !s.InheritUserConfig {
		args = append(args, "--setting-sources", ownSettingSources)
	}
	if s.Settings != "" {
		args = append(args, "--settings", s.Settings)
	}
	for _, d := range s.PluginDirs {
		args = append(args, "--plugin-dir", d)
	}
	if s.SkillsDir != "" {
		args = append(args, "--add-dir", s.SkillsDir)
	}
	// Only the servers KARMAX hands over (MCPConfig), plus any the operator
	// allowlisted (harness.mcp_servers → OnlyMCPConfig), not the operator's
	// whole Claude Code config: without this every session started a process
	// tree for each of their servers. Before --mcp-config, which is variadic.
	if !s.InheritMCP {
		args = append(args, "--strict-mcp-config")
		if s.OnlyMCPConfig != "" {
			// A repeated --mcp-config adds to this one, so a per-session server
			// (extraArgs) still joins the allowed set.
			args = append(args, "--mcp-config", s.OnlyMCPConfig)
		}
	}
	// No positional prompt here to collide with; still appended last, and tested.
	return append(args, extraArgs(Options{MCPConfig: s.MCPConfig, SystemPrompt: s.SystemPrompt})...)
}

// spawn starts a harness process for this session.
//
// resume decides which of the two mutually exclusive session flags is used: the
// CLI rejects --session-id together with --resume, so a revived session passes
// only --resume and a new one only --session-id. Minting the uuid ourselves is
// what makes the session addressable before it has said anything.
func spawn(ctx context.Context, bin string, s *Session, workdir string, resume bool, env []string, fallbackModel string) error {
	args := spawnArgs(s, resume, fallbackModel)

	if err := os.MkdirAll(workdir, 0o755); err != nil {
		return fmt.Errorf("harness workdir: %w", err)
	}

	name, argv := launchArgv(s.Launch, workdir, bin, args)
	name, argv = wrapArgv(s.Limit, name, argv)
	cmd := exec.Command(name, argv...)
	cmd.Dir = workdir
	cmd.Env = env
	if s.Confine != nil {
		cmd.Env = append(s.Confine.environ(env), s.Confine.Env...)
	}
	setProcessGroup(cmd)
	if s.Thinking {
		// Extended thinking is off unless the child is given a budget for it.
		cmd.Env = append(slices.Clip(cmd.Env), "MAX_THINKING_TOKENS=8000")
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("harness stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("harness stdout: %w", err)
	}
	// The last of what it says on stderr, for saying why it died.
	s.stderr = &tailBuffer{}
	cmd.Stderr = s.stderr
	// stderr is copied through a pipe; a child the CLI left behind can hold
	// that pipe open long after the CLI died. Wait gives it this long, then
	// closes it, so a dead CLI is noticed in a moment, not the child's life.
	cmd.WaitDelay = stderrGrace

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start harness: %w", err)
	}

	s.cmd = cmd
	s.resumed = resume
	s.pipe = stdin
	s.stdin = bufio.NewWriter(stdin)
	s.events = make(chan event, 64)
	s.slot = make(chan struct{}, 1)
	s.closed = make(chan struct{})
	s.exited = make(chan struct{})

	go func() {
		defer close(s.events)
		// Reaping happens here, after stdout has been drained: waiting earlier
		// would race the reads, and never waiting leaves a zombie per session.
		defer func() {
			_ = cmd.Wait()
			close(s.exited)
		}()
		defer s.endBackground()
		sc := bufio.NewScanner(stdout)
		// A single event can carry a whole tool result, which is far larger
		// than the default 64KB line budget.
		sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for sc.Scan() {
			var ev event
			if json.Unmarshal(sc.Bytes(), &ev) != nil {
				// Not a reason to kill a session, but kept with stderr: it may say why one died.
				_, _ = s.stderr.Write(append(append([]byte(nil), sc.Bytes()...), '\n'))
				continue
			}
			if !s.dispatch(ev) {
				return
			}
		}
		if sc.Err() != nil {
			s.missed()
		}
	}()
	return nil
}

// ErrSessionBusy is a caller that gave up waiting behind a turn the session
// started by itself, or one another caller is running. The session is
// healthy; it was simply busy.
var ErrSessionBusy = errors.New("harness: the session is busy with a turn another session asked for")

// ErrTurnNotSent is a caller whose time ran out before its turn was written.
// Nothing reached the session, which is left exactly as it was.
var ErrTurnNotSent = errors.New("harness: the caller's time ran out before its turn was sent")

// ErrTurnTimedOut is a turn that was written and ran past its kind's turn
// timeout: the work is longer than a turn, not broken.
var ErrTurnTimedOut = errors.New("harness turn timed out")

// bgTurn is an unsolicited turn being assembled by the reader.
type bgTurn struct {
	turn Turn
	text strings.Builder
	done chan struct{} // closed when the turn ends, or the process does
	// late: the rest of a turn its caller gave up on; claim is that caller's
	// OnLate, which hears it instead of the background handler.
	late  bool
	claim func(Turn)
	// asked is the context of that caller, nil for a turn nobody asked for.
	asked context.Context
	line  string // owed: the id of the line it answers
}

// aftermath is what became known of a given-up turn after its caller left.
type aftermath struct {
	calls []ToolCall // begun by the turn after that
	// told are those of a turn that ended after that: they are accounted with
	// its late answer. heard is closed once that answer's handler is done.
	told  []ToolCall
	heard chan struct{}
	// unsure: the session may have done more than was read of it. It was
	// killed, or its output was not read to the end.
	unsure bool
}

// lateAnswerGrace is how long a caller that gave up on a turn waits for the
// handler of its late answer, so that it knows of it before it goes on.
const lateAnswerGrace = 10 * time.Second

// readerGrace is how long a caller that gave up on a turn waits for the reader
// of its closed session to end. It ends with the session's processes, unless one
// that got away holds their output open. It comes on top of what Close takes, and
// the two can be longer than a stopping process waits for its turns
// (internal/agent, turnsEndWithin): a turn still at work then is written down as
// one that acted, and is not run again (stillAtWork).
const readerGrace = 2 * time.Second

// afterClose is the aftermath of the turn given up on last, once Close has
// returned. whole is Options.ToldEnd.
func (s *Session) afterClose(whole bool) aftermath {
	out := s.readAftermath()
	switch {
	case out.heard == nil:
	case !whole:
		out.told, out.unsure = nil, true
	default:
		select {
		case <-out.heard:
		case <-time.After(lateAnswerGrace):
		}
	}
	return out
}

func (s *Session) readAftermath() aftermath {
	// Close returns once the processes are gone. The reader may still have their
	// last lines to read then, and until it has, the calls in them are nobody's.
	exited := s.diedWithin(readerGrace)
	s.route.Lock()
	defer s.route.Unlock()
	out := s.after
	out.calls = append([]ToolCall(nil), out.calls...)
	if !exited {
		out.unsure = true
		return out
	}
	// What the reader had queued for the caller as it left.
	var rest Turn
	for {
		select {
		case ev, ok := <-s.events:
			if ok {
				rest.absorb(ev)
				continue
			}
		case <-time.After(time.Second): // the reader closes it as it ends
			out.unsure = true
		}
		out.calls = append(out.calls, rest.ToolCalls...)
		return out
	}
}

// missed notes that some of the session's output was not read.
func (s *Session) missed() {
	s.route.Lock()
	s.after.unsure = true
	s.route.Unlock()
}

// maxPrelude caps the housekeeping lines kept between turns.
const maxPrelude = 32

// opensTurn reports whether an event can only be part of a turn. Anything
// else seen between turns (system notices, rate-limit updates) is
// housekeeping, and must never make the next caller wait.
func opensTurn(ev event) bool {
	switch ev.Type {
	case "assistant", "user", "stream_event":
		return true
	}
	return false
}

// dispatch hands one event to a waiting Send, or folds it into a background
// turn. It reports false once the session is closed.
func (s *Session) dispatch(ev event) bool {
	s.takeUp(ev)
	s.noteReads(ev)
	s.noteLeft(ev)
	s.route.Lock()
	// A turn that opens before the Send has written is the session's own, and the
	// Send waits for it. So is one that opens before the process took the line up.
	if s.waiting && (s.written && !s.untaken() || s.bg == nil && !opensTurn(ev) && ev.Type != "result") {
		// Its result ends the turn here, not when the caller has read it: a
		// line after it is a turn the session started by itself.
		if s.written && ev.Type == "result" {
			s.waiting, s.line = false, ""
			ev.cost = s.turnCost(ev.TotalCostUSD) // before the next turn's
		}
		s.route.Unlock()
		select {
		case s.events <- ev:
			return true
		case <-s.closed:
			s.missed()
			return false
		}
	}
	if s.bg == nil {
		if !opensTurn(ev) {
			// A result with no turn open closes nothing; drop it.
			if ev.Type != "result" {
				if len(s.prelude) == maxPrelude {
					s.prelude = s.prelude[1:]
				}
				s.prelude = append(s.prelude, ev)
			}
			s.route.Unlock()
			return true
		}
		s.bg = &bgTurn{done: make(chan struct{})}
		if s.onStep != nil {
			since := time.Duration(-1)
			if s.line != "" || s.owed != nil {
				since = time.Since(s.writtenAt)
			}
			s.onStep(true, since)
		}
		for _, p := range s.prelude {
			s.bg.turn.absorb(p)
		}
		s.prelude = nil
	}
	b := s.bg
	b.turn.absorb(ev)
	if ev.Type == "assistant" {
		for _, c := range ev.Message.Content {
			if c.Type == "text" {
				b.text.WriteString(c.Text)
			}
		}
	}
	if ev.Type != "result" {
		s.route.Unlock()
		return true
	}
	s.bg = nil
	heard := func() {}
	if b.late {
		done := make(chan struct{})
		s.after.told, s.after.heard = append(s.after.told, b.turn.ToolCalls...), done
		heard = func() { close(done) }
	}
	s.route.Unlock()
	if ev.Result == "" {
		b.turn.Text = strings.TrimSpace(b.text.String())
	}
	b.turn.CostUSD = s.turnCost(ev.TotalCostUSD)
	b.turn.Late = b.late
	close(b.done)
	// Off the reader: a handler that sends to this same session would
	// otherwise wait on events nobody is left to read.
	switch {
	case s.onBackground != nil:
		go func() { defer heard(); s.onBackground(b.turn, b.claim) }()
	case b.claim != nil:
		go func() { defer heard(); b.claim(b.turn) }()
	default:
		heard()
	}
	return true
}

// untaken reports, with route held, that a line is written and the process, which
// says when it takes one up, has not said so.
func (s *Session) untaken() bool { return s.names && s.line != "" }

// takeUp notes that the process takes up the line that is written. A turn of its
// own that is open then ends there: the rest of it answers the line, and what it
// cost comes with that answer.
func (s *Session) takeUp(ev event) {
	s.route.Lock()
	defer s.route.Unlock()
	line := s.line
	if s.owed != nil {
		line = s.owed.line
	}
	if line == "" {
		return
	}
	named, taken := ev.names(line)
	s.names = s.names || named
	if !taken {
		return
	}
	s.line = ""
	own := s.bg
	s.bg, s.owed = s.owed, nil
	if own == nil {
		return
	}
	own.turn.Text = strings.TrimSpace(own.text.String())
	close(own.done)
	if s.onBackground != nil {
		go s.onBackground(own.turn, own.claim)
	}
}

// giveUp hands the turn in flight to the background path when its caller
// stops waiting for it after it was written. The session goes on with it; what
// it says from here — including lines already queued for the caller — is
// assembled as a background turn marked late, and given to onLate (the
// caller's Options.OnLate) when it ends. Without this the rest of the turn was
// a background turn of nobody's, and its answer was lost.
//
// It reports false, and does nothing, once the turn's result has come: the
// whole answer is in the caller's queue then, or on its way there.
func (s *Session) giveUp(onLate func(Turn)) bool {
	s.route.Lock()
	if s.written && !s.waiting {
		s.route.Unlock()
		return false
	}
	s.waiting = false
	// A process whose output has ended has nothing more to say about it.
	late := &bgTurn{done: make(chan struct{}), late: true, claim: onLate, asked: s.asked, line: s.line}
	switch {
	case s.ended:
	case s.written && s.untaken():
		s.owed = late
	case s.bg == nil:
		s.bg = late
	}
	s.line = ""
	s.route.Unlock()
	for {
		select {
		case ev, ok := <-s.events:
			if !ok {
				return true
			}
			s.dispatch(ev)
		default:
			return true
		}
	}
}

// endBackground releases anyone waiting on a background turn when the
// process goes; that turn is never finished.
func (s *Session) endBackground() {
	s.route.Lock()
	defer s.route.Unlock()
	s.ended = true
	if s.bg != nil {
		if s.bg.late {
			s.after.calls = append(s.after.calls, s.bg.turn.ToolCalls...)
		}
		close(s.bg.done)
		s.bg = nil
	}
	if s.owed != nil {
		close(s.owed.done)
		s.owed = nil
	}
}

// turnContext is the context of whoever asked for the turn that runs now, also
// one they stopped waiting for. Nil between turns, and in one nobody asked for.
func (s *Session) turnContext() context.Context {
	s.route.Lock()
	defer s.route.Unlock()
	switch {
	case s.bg != nil:
		return s.bg.asked
	case s.untaken():
		return nil // what the process does now, it does by itself
	case s.waiting:
		return s.asked
	}
	return nil
}

// inBackground reports whether an unsolicited turn is in progress.
func (s *Session) inBackground() bool {
	s.route.Lock()
	defer s.route.Unlock()
	return s.bg != nil || s.owed != nil
}

// launchArgv puts a kind's launch prefix before the binary, filling in
// {workdir}. Without a prefix it is the binary and its arguments unchanged.
func launchArgv(prefix []string, workdir, bin string, args []string) (string, []string) {
	if len(prefix) == 0 {
		return bin, args
	}
	argv := make([]string, 0, len(prefix)+len(args))
	for _, p := range prefix[1:] {
		argv = append(argv, strings.ReplaceAll(p, "{workdir}", workdir))
	}
	argv = append(argv, bin)
	return strings.ReplaceAll(prefix[0], "{workdir}", workdir), append(argv, args...)
}

// EventKind is one thing a harness can say while a turn is running.
type EventKind string

const (
	KindMessage    EventKind = "message"     // the reply, as deltas
	KindThought    EventKind = "thought"     // reasoning, when it is enabled
	KindTool       EventKind = "tool"        // a call, announced
	KindToolUpdate EventKind = "tool_update" // the same call, resolved
	KindPlan       EventKind = "plan"
)

// Event is one thing worth telling a caller while a turn is still running.
//
// Shaped after ACP's SessionUpdate rather than after any one CLI's output, so
// that a second harness is an adapter rather than a second vocabulary. The set
// is still narrower than the wire's: "conversation" and "done" are the
// endpoint's, added there because the harness has no business knowing either.
type Event struct {
	Kind EventKind

	// Text carries KindMessage and KindThought. The wire's own "error" kind
	// is written directly by internal/api/chat.go, never through an Event.
	Text string

	// Tool is set for KindTool and KindToolUpdate.
	Tool *ToolEvent

	// Plan replaces the whole plan each time. The agent revises it wholesale,
	// and merging entry by entry would invent a history it does not have.
	Plan []PlanEntry

	JobID string
}

// emit hands one parsed CLI event to the sink, if there is one.
//
// Stateless on purpose. A tool call is announced from the assistant message,
// which already carries its complete input, and resolved from the tool_result
// that follows — so nothing has to be remembered between events, and an
// update carrying only an id is merged by whoever is keeping the transcript.
func emit(sink func(Event), ev event) {
	if sink == nil {
		return
	}
	switch ev.Type {
	case "stream_event":
		if ev.StreamEvent.Type != "content_block_delta" {
			return
		}
		switch ev.StreamEvent.Delta.Type {
		case "text_delta":
			// Empty deltas arrive under subscription auth (no actual text to forward) or mid-streaming;
			// both are waste: empty traffic for no words, and a JSON encode-decode for the sink each.
			if ev.StreamEvent.Delta.Text != "" {
				sink(Event{Kind: KindMessage, Text: ev.StreamEvent.Delta.Text})
			}
		case "thinking_delta":
			// Same as text_delta: subscription auth sends empty thinking blocks by the dozen.
			if ev.StreamEvent.Delta.Thinking != "" {
				sink(Event{Kind: KindThought, Text: ev.StreamEvent.Delta.Thinking})
			}
		}

	case "assistant":
		// Text is not emitted here: the deltas above already streamed it, and
		// this block is that same text again, sent whole — emitting it too
		// would double every reply.
		for _, c := range ev.Message.Content {
			if c.Type != "tool_use" {
				continue
			}
			// The plan is the useful artifact; a line saying "kept track" is
			// not. The tool_result that follows is dropped by the consumer,
			// which ignores updates for calls it never saw announced.
			if c.Name == "TodoWrite" {
				if plan := planFrom(c.Input); plan != nil {
					sink(Event{Kind: KindPlan, Plan: plan})
				}
				continue
			}
			sink(Event{Kind: KindTool, Tool: &ToolEvent{
				ID:        c.ID,
				Title:     toolTitle(c.Name, c.Input),
				Kind:      toolKind(c.Name),
				Status:    StatusInProgress,
				Locations: toolLocations(c.Name, c.Input),
				Input:     truncateJSONStrings(c.Input),
			}})
		}

	case "user":
		for _, c := range ev.Message.Content {
			if c.Type != "tool_result" {
				continue
			}
			status := StatusCompleted
			if c.IsError {
				status = StatusFailed
			}
			sink(Event{Kind: KindToolUpdate, Tool: &ToolEvent{
				ID:     c.ToolUseID,
				Status: status,
				Output: truncateOutput(toolResultText(c.Content)),
			}})
		}
	}
}

// replay drives emit over a fixed list, so the sink can be tested without a
// subprocess.
func replay(sink func(Event), evs []event) {
	for _, ev := range evs {
		emit(sink, ev)
	}
}

// absorb folds one CLI event into the turn being assembled.
//
// Split out of Send so the turn's own bookkeeping can be tested without a
// subprocess: Send owns the loop and the timeouts, this owns the fields.
func (t *Turn) absorb(ev event) {
	switch ev.Type {
	case "rate_limit_event":
		t.Limits = ev.RateLimitInfo
	case "assistant":
		if ev.Message.Model != "" {
			t.Model = ev.Message.Model
		}
		for _, c := range ev.Message.Content {
			if c.Type == "tool_use" {
				t.ToolCalls = append(t.ToolCalls, ToolCall{
					ID:      c.ID,
					Name:    c.Name,
					Input:   c.Input,
					Command: shellCommand(c.Name, c.Input),
				})
			}
		}
	case "user":
		for _, c := range ev.Message.Content {
			if c.Type != "tool_result" || !c.IsError {
				continue
			}
			for i := range t.ToolCalls {
				if t.ToolCalls[i].ID == c.ToolUseID {
					t.ToolCalls[i].Failed = true
				}
			}
		}
	case "result":
		t.Usage = ev.Usage
		t.CostUSD = ev.TotalCostUSD
		t.NumTurns = ev.NumTurns
		t.Duration = time.Duration(ev.DurationMS) * time.Millisecond
		if ev.Result != "" {
			t.Text = ev.Result
		}
		if ev.IsError {
			t.Err = resultError(ev)
		}
	}
}

// maxResultError bounds the message kept from a failed result, in characters.
const maxResultError = 500

// resultError says why a turn failed, in the CLI's own words. The subtype of a
// failed turn is often still "success", so it is used only when nothing else
// was said and it says something else.
func resultError(ev event) error {
	var parts []string
	if state := strings.TrimSpace(ev.APIErrorState); state != "" {
		parts = append(parts, state)
	}
	if msg := strings.TrimSpace(ev.Result); msg != "" {
		if r := []rune(msg); len(r) > maxResultError {
			msg = string(r[:maxResultError]) + "…"
		}
		parts = append(parts, msg)
	}
	if len(parts) == 0 && ev.Subtype != "" && ev.Subtype != "success" {
		parts = append(parts, ev.Subtype)
	}
	if len(parts) == 0 {
		parts = append(parts, "the turn failed and gave no reason")
	}
	return fmt.Errorf("harness error: %s", strings.Join(parts, ": "))
}

// Send asks one question and reads until the turn completes.
//
// The result event is the only reliable delimiter: text arrives in pieces, tool
// calls interleave, and nothing else says "this exchange is over".
func (s *Session) Send(ctx context.Context, text string, timeout time.Duration, sink func(Event)) (Turn, error) {
	return s.send(ctx, text, timeout, sink, nil, nil)
}

// ErrNothingWritten is in the error of a turn whose write failed before a byte
// of it reached the session: the session did nothing of it.
var ErrNothingWritten = errors.New("nothing of the turn was written")

// nothingWritten is an error that is also ErrNothingWritten, in its own words.
type nothingWritten struct{ error }

func (e nothingWritten) Unwrap() error        { return e.error }
func (e nothingWritten) Is(target error) bool { return target == ErrNothingWritten }

// unwritten is err, the failure of a write that took n bytes of a turn.
func unwritten(n int, err error) error {
	if n > 0 {
		return err
	}
	return nothingWritten{err}
}

// send is Send, with onLate to hear the rest of the turn if the caller stops
// waiting for it once it has been written (see giveUp).
func (s *Session) send(ctx context.Context, text string, timeout time.Duration, sink func(Event), onLate func(Turn), onWrite func()) (Turn, error) {
	defer s.release() // open()'s claim, only once nothing of this turn is left
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	// One turn at a time: the protocol has no request ids. A caller waits for
	// the turn ahead of it the way it waits out one the session started by
	// itself — no longer than its own context or the turn timeout. A plain
	// mutex here ignored both, so a caller whose time had run out still wrote
	// its message once the lock came free, and the error that followed killed
	// the session in the middle of the turn it had just started.
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return Turn{}, fmt.Errorf("%w: %w", ErrSessionBusy, ctx.Err())
	case <-deadline.C:
		return Turn{}, fmt.Errorf("%w (another caller's turn still running after %s)", ErrSessionBusy, timeout)
	}
	defer func() { <-s.slot }()
	s.busy.Store(true)
	defer s.busy.Store(false)

	id := uuid.NewString()
	line, err := userEvent(id, text)
	if err != nil {
		return Turn{}, err
	}

	var turn Turn
	// A turn the session started by itself is finished before this one is
	// written, so neither one's events land on the other.
	// free returns with route held and no such turn open.
	free := func() error {
		for {
			s.route.Lock()
			open := s.bg
			if open == nil {
				open = s.owed
			}
			if open == nil {
				return nil
			}
			done := open.done
			s.route.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				return fmt.Errorf("%w: %w", ErrSessionBusy, ctx.Err())
			case <-deadline.C:
				return fmt.Errorf("%w (still running after %s)", ErrSessionBusy, timeout)
			}
		}
	}
	if err := free(); err != nil {
		return turn, err
	}
	s.waiting, s.written, s.asked = true, false, ctx
	if s.leftoversLocked(ctx) {
		// Too late to start the process over: this turn is nobody's.
		s.asked = memory.WithSource(ctx, memory.Source{})
	}
	for _, p := range s.prelude {
		turn.absorb(p)
	}
	s.prelude = nil
	s.route.Unlock()
	defer func() {
		s.route.Lock()
		s.waiting, s.line = false, ""
		s.route.Unlock()
	}()
	// Lines that reached the buffer after the last turn ended belong to no
	// turn. Housekeeping is kept; anything else would be read as this turn's.
	for drained := false; !drained; {
		select {
		case ev, ok := <-s.events:
			if !ok {
				return turn, fmt.Errorf("harness exited between turns")
			}
			if !opensTurn(ev) && ev.Type != "result" {
				turn.absorb(ev)
			}
		default:
			drained = true
		}
	}
	// The last moment nothing has been written. A caller whose time is gone
	// leaves the session as it found it: a turn written now is one nobody
	// will read, and the error after it would cost the session.
	if err := ctx.Err(); err != nil {
		return turn, fmt.Errorf("%w: %w", ErrTurnNotSent, err)
	}
	if onWrite != nil {
		onWrite()
	}

	// The session may have begun a turn of its own since it was found free.
	if err := free(); err != nil {
		return turn, err
	}
	s.written, s.line, s.writtenAt = true, id, time.Now()
	s.route.Unlock()
	if s.onStep != nil {
		s.onStep(false, 0)
	}
	// The waits above are not this turn's own time.
	if !deadline.Stop() {
		<-deadline.C
	}
	deadline.Reset(timeout)
	// Held only around the write itself, not the turn that follows: a Close
	// racing in here waits a few instructions, never minutes.
	s.writeMu.Lock()
	n, writeErr := s.stdin.Write(line)
	var flushErr error
	if writeErr == nil {
		flushErr = s.stdin.Flush()
		n -= s.stdin.Buffered()
	}
	s.writeMu.Unlock()
	if writeErr != nil {
		return Turn{}, unwritten(n, fmt.Errorf("harness stdin closed: %w", writeErr))
	}
	if flushErr != nil {
		return Turn{}, unwritten(n, fmt.Errorf("harness stdin flush: %w", flushErr))
	}

	var sb strings.Builder
	taken := false
	gone, over := ctx.Done(), deadline.C
	for {
		select {
		case <-gone:
			if !s.giveUp(onLate) {
				gone, over = nil, nil // the answer is there: read it
				continue
			}
			return turn, ctx.Err()
		case <-over:
			// The session is not trustworthy after a timeout: the process may
			// still be mid-turn and its next events would land on the wrong
			// question. The caller resumes, which starts a clean process on the
			// same transcript. Whatever the process still says about this
			// turn goes to the background path, as the rest of it (giveUp).
			if !s.giveUp(onLate) {
				gone, over = nil, nil
				continue
			}
			return turn, fmt.Errorf("%w after %s", ErrTurnTimedOut, timeout)
		case ev, ok := <-s.events:
			if !ok {
				return turn, fmt.Errorf("harness exited mid-turn")
			}
			if _, now := ev.names(id); now && !taken {
				// Neither is a turn of the session's own that ran before it.
				taken = true
				if over != nil && deadline.Stop() {
					deadline.Reset(timeout)
				}
			}
			emit(sink, ev)
			turn.absorb(ev)
			switch ev.Type {
			case "system":
				if ev.SessionID != "" {
					s.ID = ev.SessionID // authoritative, in case the CLI reassigns
				}
			case "assistant":
				// The builder is the loop's own running total; absorb has no
				// access to it and only fills Text from a non-empty result.
				for _, c := range ev.Message.Content {
					if c.Type == "text" {
						sb.WriteString(c.Text)
					}
				}
			case "result":
				if ev.Result == "" {
					turn.Text = strings.TrimSpace(sb.String())
				}
				turn.CostUSD = ev.cost
				return turn, turn.Err
			}
		}
	}
}

// Close stops the process, politely then not.
//
// Never takes mu: Send holds it for a whole turn, sometimes minutes, and
// Close has to be able to interrupt that turn rather than wait it out — that
// is the entire reason a caller reaches for Close instead of just letting
// the turn finish. What it does take is writeMu, for exactly as long as its
// own Flush call: bufio.Writer is not safe for concurrent use, and without
// this, this Flush races Send's own Write+Flush on the same writer whenever
// Close is called on a session with a turn in flight — a genuine, -race
// -detected data race, independent of whether killing that turn was the
// right call (see the harness.close and harness.model call sites for that
// judgement).
//
// EOF goes first. It is the polite exit for a stream-json session, and the only
// one that crosses a launch prefix: a signal reaches the docker (or ssh) client,
// not the CLI behind it, and killing the client can strand the CLI wherever it
// runs. So a launched session is given launchedExitGrace to exit on EOF before
// it is signalled; a local one is signalled at once, as it always was, because
// Close is also how a running turn is interrupted.
//
// The signals go to the session's process group (spawn starts it in its own),
// and Close does not return while anything the session started is still
// running: a `pnpm install` a session began outlived it before, most of all
// when the session was killed. The CLI starts each shell command in a session
// of its own, out of reach of any group signal, so the processes below it are
// read before it is told anything (descendants) and ended after it is gone.
func (s *Session) Close() {
	s.once.Do(func() {
		var tree []proc
		if s.cmd != nil && s.cmd.Process != nil && !s.hasExited() {
			tree = descendants(s.cmd.Process.Pid)
		}
		close(s.closed)
		if s.stdin != nil {
			s.writeMu.Lock()
			_ = s.stdin.Flush()
			if s.pipe != nil {
				_ = s.pipe.Close()
			}
			s.writeMu.Unlock()
		}
		if s.cmd == nil || s.cmd.Process == nil {
			return
		}
		pid := s.cmd.Process.Pid
		if len(s.Launch) > 0 {
			select {
			case <-s.exited:
			case <-time.After(launchedExitGrace):
			}
		}
		if !s.hasExited() {
			_ = signalGroup(pid, syscall.SIGINT)
			// The reader goroutine owns Wait; this only waits for it to finish.
			select {
			case <-s.exited:
			case <-time.After(killGrace):
				// Anything started while it was being asked to stop.
				tree = append(tree, descendants(pid)...)
				s.missed()
				_ = signalGroup(pid, syscall.SIGKILL)
			}
		}
		endLeftovers(pid, tree)
		if s.Unit != "" && s.stopUnit != nil {
			s.stopUnit(s.Unit)
		}
	})
}

// stderrGrace is how long Wait lets a dead CLI's children hold its stderr.
const stderrGrace = 250 * time.Millisecond

// diedWithin reports whether the process exited within d of now.
func (s *Session) diedWithin(d time.Duration) bool {
	select {
	case <-s.exited:
		return true
	case <-time.After(d):
		return false
	}
}

func (s *Session) hasExited() bool {
	select {
	case <-s.exited:
		return true
	default:
		return false
	}
}

// endLeftovers ends what is still running of a closed session: its process
// group, and tree, the processes it had started. SIGTERM first, so a command
// can clean up after itself; SIGKILL for whatever is left after killGrace.
func endLeftovers(leader int, tree []proc) {
	left := leftovers(leader, tree)
	if len(left) == 0 {
		return
	}
	for _, p := range left {
		signalProc(p, syscall.SIGTERM)
	}
	deadline := time.Now().Add(killGrace)
	for len(left) > 0 {
		if time.Now().After(deadline) {
			for _, p := range left {
				signalProc(p, syscall.SIGKILL)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
		left = leftovers(leader, tree)
	}
}

// launchedExitGrace is how long Close waits for a launched session to exit on
// EOF before signalling it.
const launchedExitGrace = 5 * time.Second

// killGrace is how long a signalled process is given to exit before SIGKILL.
const killGrace = 3 * time.Second

// Busy reports whether a turn is in flight, so nothing closes a session that is
// still working.
//
// A turn the session started by itself counts: closing it mid-turn would lose
// whatever another session asked of it.
func (s *Session) Busy() bool {
	return s != nil && (s.busy.Load() || s.claims.Load() > 0 || s.inBackground())
}

// claim marks the session busy before Send has actually been called on it.
// Supervisor.open uses this the moment it decides to hand a session back
// for reuse (or hands back a freshly spawned one), while it still holds its
// own lock — so a concurrent CloseIfIdle, which checks Busy under that same
// lock, can never see the session as idle in the gap between open returning
// it and the caller's own call to Send actually starting. Each caller has a
// claim of its own, which its Send gives back when it returns: the turn that
// ends does not take the claim of the one in line behind it.
func (s *Session) claim() { s.claims.Add(1) }

// release gives one claim back, for a session opened with no turn to run, such
// as a revived resident one, and at the end of every Send. A Send on a session
// nobody claimed has none to give back.
func (s *Session) release() {
	for n := s.claims.Load(); n > 0; n = s.claims.Load() {
		if s.claims.CompareAndSwap(n, n-1) {
			return
		}
	}
}

// Alive reports whether the process is still running.
func (s *Session) Alive() bool {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return false
	}
	select {
	case <-s.closed:
		return false
	case <-s.exited:
		return false
	default:
	}
	// Signal 0 asks the kernel whether the pid is still ours without disturbing
	// it. It must be syscall.Signal(0), not nil: Go type-asserts the argument to
	// syscall.Signal, so a nil signal fails that assertion and returns EINVAL —
	// which read as "dead" for every healthy process, so every send respawned
	// the session it should have reused and paid a cold start to do it.
	return s.cmd.Process.Signal(syscall.Signal(0)) == nil
}

// PID is the process id, for the orphan sweep after a restart.
func (s *Session) PID() int {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return "unknown"
}

// readsNothing are the CLI's own tools that show a session nothing it did not
// write itself.
var readsNothing = map[string]bool{"TodoWrite": true, "ToolSearch": true, "Write": true, "Edit": true, "MultiEdit": true,
	"NotebookEdit": true, "ExitPlanMode": true, "KillShell": true, "KillBash": true}

// notesItself reports a tool of KARMAX's own servers, and any server's
// save_memory: that one shows a session nothing but that it saved.
func (s *Session) notesItself(tool string) bool {
	server, name, ok := strings.Cut(strings.TrimPrefix(tool, "mcp__"), "__")
	if !ok || !strings.HasPrefix(tool, "mcp__") {
		return false
	}
	return server == circle.ServerName || s.MemoryServer != "" && server == notInToolName.ReplaceAllString(s.MemoryServer, "_") || name == "save_memory"
}

// notInToolName is what Claude Code writes as _ when it names a server's tools.
var notInToolName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// endsWithItsCall are the CLI's tools that leave nothing running which could
// call KARMAX later.
var endsWithItsCall = map[string]bool{"Read": true, "Glob": true, "Grep": true, "LS": true, "WebFetch": true, "WebSearch": true,
	"BashOutput": true, "TaskOutput": true, "AskUserQuestion": true, "EnterPlanMode": true}

// noteLeft notes whom the turn is for that uses a tool which may leave something
// running: a shell, a sub-agent, another server's. All of it has this process's
// token, so what it asks in a later turn looks like that turn's.
func (s *Session) noteLeft(ev event) {
	if ev.Type != "assistant" || s.keepsApart == nil {
		return
	}
	for _, c := range ev.Message.Content {
		if c.Type != "tool_use" || readsNothing[c.Name] || endsWithItsCall[c.Name] || s.notesItself(c.Name) {
			continue
		}
		var who memory.Asker
		if ctx := s.turnContext(); ctx != nil {
			who = memory.SourceFrom(ctx).Asker()
		}
		var in struct {
			Background bool `json:"run_in_background"`
		}
		_ = json.Unmarshal(c.Input, &in)
		s.route.Lock()
		if !slices.ContainsFunc(s.left, func(a memory.Asker) bool { return sameRights(a, who) }) {
			s.left = append(s.left, who)
		}
		if in.Background {
			s.leftJobs++
		}
		s.route.Unlock()
	}
}

func sameRights(a, b memory.Asker) bool {
	return a.Operator == b.Operator && a.Conversation == b.Conversation && a.Boundary == b.Boundary
}

// leftovers reports that somebody else's turn may have left something running
// here that would be told, in a turn of ctx, what only this one may be told. The
// operator's own leftovers, and a turn of nobody known, lose nothing by it.
func (s *Session) leftovers(ctx context.Context) bool {
	s.route.Lock()
	defer s.route.Unlock()
	return s.leftoversLocked(ctx)
}

// jobsLeft is how many background commands turns of this process started.
func (s *Session) jobsLeft() int {
	s.route.Lock()
	defer s.route.Unlock()
	return s.leftJobs
}

func (s *Session) leftoversLocked(ctx context.Context) bool {
	who := memory.SourceFrom(ctx).Asker()
	if s.keepsApart == nil || len(s.left) == 0 || !who.Operator && who.Conversation == "" || !s.keepsApart() {
		return false
	}
	return slices.ContainsFunc(s.left, func(a memory.Asker) bool { return !a.Operator && !sameRights(a, who) })
}

// noteReads notes for the turn that the session uses a tool which can read
// something of somebody's and does not say what: a shell, a file, the web,
// another server's. KARMAX's own note themselves what they show, also under the
// name of the server they stand in for.
func (s *Session) noteReads(ev event) {
	if ev.Type != "assistant" {
		return
	}
	for _, c := range ev.Message.Content {
		if c.Type == "tool_use" && !readsNothing[c.Name] && !s.notesItself(c.Name) {
			if ctx := s.turnContext(); ctx != nil {
				memory.Saw(ctx, memory.Source{})
			}
			return
		}
	}
}
