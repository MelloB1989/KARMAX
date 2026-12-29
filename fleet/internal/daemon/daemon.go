// Package daemon is fleetd's core: every tick it observes each worker (an
// agent's session slot; config.Worker), records what it saw, decides
// (reconcile.Decide) and acts. It is also the
// fleet's system of record — assignments, completions, relays, archives and
// restores all go through here and into the ledger.
package daemon

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/cleanup"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hostctl"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/recreate"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/vault"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Box is one worker's slot in its container, as fleetd uses it.
// *agent.Agent is the real one.
type Box interface {
	archive.Source
	archive.Sink
	Observe(ctx context.Context, now time.Time) (reconcile.Obs, error)
	AckEvents(ctx context.Context) error
	// Start starts the container when Docker left it stopped.
	Start(ctx context.Context) error
	Restart(ctx context.Context, sessionID string) error
	Fresh(ctx context.Context) error
	Prompt(ctx context.Context, text string) error
	Peek(ctx context.Context, n int) (string, error)
	StopPID(ctx context.Context, pid int) error
	DeleteTranscript(ctx context.Context, sid string) error
	Relay(ctx context.Context, to, from, text string) error
	// Interrupt presses Escape in the agent's pane, stopping what it is doing.
	Interrupt(ctx context.Context) error
	// Keys presses keys in the agent's pane: a dialog's answer.
	Keys(ctx context.Context, keys ...string) error
	// Taken says why the pane is a person's just now (attached, a draft), "" when it is not.
	Taken(ctx context.Context) (string, error)
	// AckOutbox removes queued messages from the container's outbox.
	AckOutbox(ctx context.Context, files []string) error
	// KillSessionProcs ends what a session left running, once it is gone.
	KillSessionProcs(ctx context.Context, sid string) (int, error)
	// PutFiles unpacks a tar stream into a directory under /work or /tmp.
	PutFiles(ctx context.Context, dir string, tarball io.Reader) error
	// GetFiles writes a tar of a path under /work or /tmp.
	GetFiles(ctx context.Context, path string, w io.Writer) error
	// Rsh runs a command in the container, streaming stdin and stdout.
	Rsh(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error)
}

// Pusher tells the orchestrator about a state change.
type Pusher interface {
	Push(ctx context.Context, event, agent, text string, st reconcile.State) error
}

// Notifier tells you, on your phone.
type Notifier interface {
	Notify(ctx context.Context, text string) error
}

// Fleet is fleetd's state.
type Fleet struct {
	cfg    *config.Config
	people func() map[string]who.Entry // SetPeople
	db     *ledger.DB
	box    func(name string) Box
	push   Pusher
	notify Notifier
	assist assistantDesk // assistant.go

	// One lock per worker, held for a whole tick of that worker and for
	// every API call that changes it: an assignment must not land between a
	// tick reading the state and writing it back.
	locks  map[string]*sync.Mutex
	mu     sync.Mutex // guards states
	runMu  sync.Mutex // Run, Assign: pick and assign are one critical section
	calls  sync.Map   // the approvals whose call this fleetd is making now, by id
	states map[string]reconcile.State
	// held is what each worker's session was given (held.go); under mu.
	held map[string]heldWork

	lastRetain time.Time
	// Facts for the memory all share (projectnotes.go): one is proposed, and one pass hands them on, at a time.
	proposing, sharing sync.Mutex
	sharedAt           time.Time // the tick's last pass
	// The cleanup pass (cleanup.go): one at a time, the scheduled one's
	// last start, and where its script runs (tests replace both).
	cleanMu     sync.Mutex
	cleanWG     sync.WaitGroup
	lastCleanup time.Time
	cleanLock   string // cleanBox's, in a container
	cleanIn     func(ctx context.Context, worker, script string, args ...string) ([]byte, error)
	cleanHere   func(ctx context.Context, args ...string) ([]byte, error)
	// probes is where each sandbox's network probe is (sandbox.go); probeWG
	// counts the ones at work.
	probeMu sync.Mutex
	probes  map[string]probing
	probeWG sync.WaitGroup
	// alerted is when each alert text last went out (firstAlert).
	alerted map[string]time.Time
	// relayBackoff is the pauses before a relay that did not get through is
	// tried again (relay).
	relayBackoff []time.Duration
	// holdAfter is how long a message that must not be lost (send) is tried
	// before it is held for later.
	holdAfter time.Duration
	// quietWait is how long a follow-up that opens a task again waits for a
	// session that was just written to (reserveReopened).
	quietWait time.Duration
	// rights is RightsChanged's (access.go).
	rights struct {
		mu      sync.Mutex
		changed chan struct{}
	}
	// beforeBrief, when set, runs after an assignment's skills and before its brief: the tests'.
	beforeBrief func()
	// heldRead, when set, runs once SessionTasks has read the ledger: the tests'.
	heldRead func()
	// sendMus keeps each receiver's messages in order: one send or resend to
	// a receiver at a time.
	sendMus map[string]*sync.Mutex
	// resendFailed is when a receiver's pending messages last failed to go
	// out (resend waits resendEvery, longer after each failure in a row:
	// resendFails counts them).
	resendFailed map[string]time.Time
	resendFails  map[string]int
	orch         orchestratorWatch // orchestrator.go
	// archiveWaits holds back a rotation that failed (rotatewait.go).
	archiveWaits archiveWaits
	// outboxAlerted keys the queued messages you were told cannot be sent.
	outboxAlerted map[string]bool
	// soonEvery is how often an agent whose task is done is looked at until
	// it has rotated (0: only at the tick).
	soonEvery time.Duration
	// waitEvery is how often Wait looks again.
	waitEvery time.Duration
	// asks are the questions agents are blocked on (fleetctl ask), by task.
	askMu    sync.Mutex
	answerMu sync.Mutex // AnswerQuestion; taken before askMu
	asks     map[string]*ask
	// git runs git in a directory; tests replace it.
	git func(ctx context.Context, dir string, args ...string) (string, error)
	// The pacing and outside calls below are their package defaults; tests replace them per fleet.
	modelPoll, modelWait, sessionWait time.Duration
	alertWait                         time.Duration // alertOut's limit for one alert
	orchestratorAskPoll               time.Duration
	leadBriefTries                    int
	leadBriefEvery                    time.Duration
	jobBoardLimit                     int
	sudoCheck                         func(ctx context.Context, user string, argv ...string) (bool, error)
	rescueHere                        func(ctx context.Context, args ...string) ([]byte, error)
	hostRun                           hostctl.Runner
	hostDocker                        recreate.Runner
	// Memory, when set, is the operator's long-term memory, read for callers
	// (Recall); nil is memory off.
	Memory Recaller
	// BriefNotes, when set, is what the shared memory has beside the brief of a
	// task that a person or a project's lead gave.
	BriefNotes func(ctx context.Context, t ledger.Task, brief string) string
	// Spread is the time a tick starts its looks over, evenly; 0 is all at
	// once. Set it between ticks only.
	Spread time.Duration
	// HostStats, when set, samples container resource use per host.
	HostStats func(ctx context.Context, host string) ([]ledger.HostSample, error)
	// Karmax, when set, is the KARMAX gateway's door to KARMAX's tools.
	Karmax Gateway
	// AWSDash, when set, reads the operator's AWS account (aws.go).
	AWSDash AWSReader
	// qprobe reads each account's live windows (probe.go); nil is off.
	qprobe *quotaProbe
	// quotas is the newest known of each account's windows (learnQuota), under mu.
	quotas map[string]reconcile.Quota
	// Log receives fleetd's own diagnostics.
	Log func(format string, args ...any)
	// startLog is Log for what New itself has to say, before Log is set.
	startLog func(format string, args ...any)
	// vault seals the secrets the operator hands agents (secrets.go).
	vault *vault.Vault

	// The watch stream (snapshot.go) and the host samples behind it
	// (hosts.go). Version and Started are fleetd's, for the snapshot.
	watch    *stream
	hosts    *hostSeries
	hostExec func(ctx context.Context, worker, script string, args ...string) ([]byte, error)
	Version  string
	Started  time.Time

	// Big projects (big.go): each part keeps its state in its own type, in its own file.
	proj  projState
	views viewRuns // view commands run, by hash (viewrun.go)
	sched schedState
	wake  wakeState // wake.go: stopped build hosts
	temps tempHosts // buildhosts.go: build hosts added while fleetd runs
	// hostPoll is how often a removal looks whether a host's jobs have ended; hostLook spaces the looks at a machine
	// that may be shutting down.
	hostPoll, hostLook time.Duration
	downWait           time.Duration                                            // how long a tick waits for the build hosts that did not answer the last time
	fleetID            string                                                   // marks the job containers this fleetd starts
	dockerEndpoint     func(ctx context.Context, exec []string) (string, error) // machines.go
	sshAddr            func(ctx context.Context, target string) string
	logsTail           time.Duration // how long a job's log may go on after the job has ended
	stopLook           time.Duration // how long after a failure fleetd may hear that it was a stop of itself (stopsNow)
	snaps              snapState
	merges             mergeState
	fresh              freshState               // fresh.go
	waiting            map[string][]*waitingRun // fresh.go, by task id; runMu guards it
	bg                 bgState                  // the passes running beside the tick (big.go)

	ruling   rulingState  // rules.go
	refusals refusalState // gitrefusals.go: refused repos not told yet

	chats       *agentchat.Manager // agentchats.go; nil without a tailnet
	devpods     *devpods.Manager   // nil when the fleet has none
	ctokens     claudeTokens       // claudetokens.go
	visits      visits             // people.go
	chatLines   repoLines          // chatrepos.go
	chatFetches chatFetches        // chatfetch.go

	watchOnce sync.Once // agentwatch.go
	watching  *agentwatch.Manager

	stand standState // standing.go: idle agents' open tasks
	// beforeStandingClose, when set by a test, runs between the last look at a
	// task reported done and its close.
	beforeStandingClose func()

	dead     map[string]reconcile.DeadLogin // signedout.go: account → its login that does not work; under mu
	logins   map[string]*loginWatch         // signedout.go: account → what was heard of its login lately; under mu
	loginWG  sync.WaitGroup                 // the tries of logins under way (checkLogins)
	outage   outage                         // signedout.go; under mu
	attached sync.Map                       // task → its RunRequest, while its brief waits for its files (Brief)

	links linkState // links.go: hosts over fleetd's own ssh, and their code mirrors
}

// New loads the fleet's remembered state.
func New(cfg *config.Config, db *ledger.DB, box func(string) Box, push Pusher, notify Notifier) (*Fleet, error) {
	states, err := db.States()
	if err != nil {
		return nil, err
	}
	quotas, err := ledgerQuotas(db)
	if err != nil {
		return nil, err
	}
	known := func(name string) Box {
		if _, ok := cfg.Worker(name); !ok && name != cfg.Orchestrator.Name {
			return noBox{name}
		}
		return box(name)
	}
	f := &Fleet{cfg: cfg, db: db, box: known, push: push, notify: notify,
		locks: map[string]*sync.Mutex{}, states: map[string]reconcile.State{}, quotas: quotas, dead: map[string]reconcile.DeadLogin{}, logins: map[string]*loginWatch{}, Log: func(string, ...any) {}, startLog: log.Printf,
		waitEvery: 500 * time.Millisecond, hostPoll: time.Second, hostLook: 10 * time.Second, logsTail: time.Minute, stopLook: 2 * time.Second, downWait: 5 * time.Second,
		dockerEndpoint: dockerEndpoint, sshAddr: sshAddr, git: runGit, relayBackoff: []time.Duration{5 * time.Second, 15 * time.Second},
		soonEvery: 5 * time.Second, holdAfter: 75 * time.Second, sendMus: map[string]*sync.Mutex{},
		resendFailed: map[string]time.Time{}, resendFails: map[string]int{}, outboxAlerted: map[string]bool{}, asks: map[string]*ask{},
		vault: vault.New(filepath.Join(cfg.StateDir, vault.KeyFile)), watch: newStream(), hosts: newHostSeries(),
		alertWait: 30 * time.Second, modelPoll: modelPoll, modelWait: modelWait, sessionWait: sessionWait, orchestratorAskPoll: orchestratorAskPoll,
		leadBriefTries: leadBriefTries, leadBriefEvery: leadBriefEvery, jobBoardLimit: jobBoardLimit,
		sudoCheck: sudoCheck, rescueHere: rescueHere, hostRun: HostRun, hostDocker: HostDocker}
	f.quietWait = f.holdAfter + 2*cfg.Thresholds.Tick
	configureGit(f.gitOptions())
	if err := f.loadTempHosts(); err != nil {
		return nil, err
	}
	if f.fleetID, err = db.FleetID(); err != nil {
		return nil, err
	}
	f.hostExec = f.readHost
	f.cleanLock = cleanLock
	f.cleanIn, f.cleanHere, f.lastCleanup = f.cleanBox, cleanup.Local, lastCleanupAt(db)
	for _, name := range append(cfg.WorkerNames(), cfg.Orchestrator.Name, "") {
		f.sendMus[name] = &sync.Mutex{}
	}
	// What the last fleetd was sending when it stopped is sent again, once
	// its receiver is up (resend).
	if err := f.oneLeadNames(); err != nil { // leadname.go
		return nil, err
	}
	if _, err := db.InterruptRelays(); err != nil {
		return nil, err
	}
	for _, w := range cfg.Workers() {
		st, ok := states[w.Name]
		if !ok {
			st = reconcile.State{Name: w.Name, Phase: reconcile.Standby}
		}
		if _, ok := quotas[w.Account]; ok {
			st = f.withQuota(st, f.learnQuota(w.Account, st.Quota, time.Now()))
		}
		if st.DeadLogin != (reconcile.DeadLogin{}) {
			f.dead[w.Account] = st.DeadLogin
		}
		f.states[w.Name] = st
		f.locks[w.Name] = &sync.Mutex{}
		_ = db.UpsertAgent(ledger.Agent{Name: w.Name, Host: w.Host, Account: w.Account, Models: w.Models,
			Container: w.Container, Image: cfg.Image, Enabled: st.Phase != reconcile.Disabled, Reason: st.DisabledReason})
	}
	if cfg.Tasks.CloseAfter() > 0 {
		if err := f.settleTasks(time.Now()); err != nil { // reopen_task.go
			return nil, err
		}
	}
	return f, nil
}

// worker is a worker's configuration; the zero Worker for a name that is
// none (the caller checked with known).
func (f *Fleet) worker(name string) config.Worker {
	w, _ := f.cfg.Worker(name)
	return w
}

// alertEvery is how often one alert text may go out: every agent on a host
// that is out of reach says the same thing in the same tick.
const alertEvery = 15 * time.Minute

// firstAlert reports whether an alert's text has not gone out in the last
// alertEvery, and records that it goes out now.
func (f *Fleet) firstAlert(text string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.alerted == nil {
		f.alerted = map[string]time.Time{}
	}
	if t, ok := f.alerted[text]; ok && now.Sub(t) < alertEvery {
		return false
	}
	for k, t := range f.alerted {
		if now.Sub(t) >= alertEvery {
			delete(f.alerted, k)
		}
	}
	f.alerted[text] = now
	return true
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (f *Fleet) archiveRoot() string { return f.cfg.StateDir + "/archive" }

// State is a worker's current state. Its map is the caller's own: a tick
// changes one while others read theirs. (Its slices are replaced, never
// written to in place.)
func (f *Fleet) State(name string) reconcile.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.states[name]
	st.Alerted = maps.Clone(st.Alerted)
	return st
}

func (f *Fleet) setState(st reconcile.State) {
	kept := st
	kept.Alerted = maps.Clone(st.Alerted) // st stays the caller's to change
	f.mu.Lock()
	st.DeadLogin = f.dead[f.worker(st.Name).Account]
	st.SignedOut = st.DeadLogin.Since()
	kept.DeadLogin, kept.SignedOut = st.DeadLogin, st.SignedOut
	f.states[st.Name] = kept
	f.mu.Unlock()
	if err := f.db.SaveState(st); err != nil {
		f.Log("ledger: save state of %s: %v", st.Name, err)
	}
}

func (f *Fleet) event(name, kind, session string, detail any) {
	var d string
	if detail != nil {
		b, _ := json.Marshal(detail)
		d = string(b)
	}
	if err := f.db.AddEvent(ledger.Event{Agent: name, At: time.Now(), Kind: kind, Session: session, Detail: d}); err != nil {
		f.Log("ledger: event %s: %v", kind, err)
	}
	if kind == "fleet.rotate" || kind == "fleet.restore" {
		f.heldChanged(name) // held.go: a fresh session
	}
	f.touch()
}

// Tick is one pass over every worker, run concurrently.
func (f *Fleet) Tick(ctx context.Context, now time.Time) {
	began := time.Now()
	f.tickStarted()
	names := f.cfg.WorkerNames()
	var last time.Duration // when the last look starts
	if n := len(names); n > 0 {
		last = f.Spread * time.Duration(n-1) / time.Duration(n)
	}
	defer func() { f.tickEnded(now, max(time.Since(began)-last, 0)) }() // the waiting is no work
	f.probeDue(now)
	f.checkLogins(now)       // signedout.go
	f.checkClaudeTokens(now) // claudetokens.go
	f.checkLeftOut(now)      // claudelogins.go
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(name string, wait time.Duration, now time.Time) {
			defer wg.Done()
			if wait > 0 {
				select {
				case <-time.After(wait):
				case <-ctx.Done():
					return
				}
			}
			f.tickOne(ctx, name, now.Add(wait))
		}(name, f.Spread*time.Duration(i)/time.Duration(len(names)), now)
	}
	if o := f.cfg.Orchestrator.Name; o != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.checkOrchestrator(ctx, o, f.box(o), now) // orchestrator.go
			f.resend(ctx, o, f.box(o), now)            // agents' reports cut short on their way
		}()
	}
	var statsMu sync.Mutex
	var stats []ledger.HostSample
	if f.HostStats != nil {
		for _, h := range f.cfg.HostNames() {
			wg.Add(1)
			go func(h string) {
				defer wg.Done()
				samples, err := f.hostStats(ctx, h) // hostnote.go
				if err != nil {
					f.tickErr(fmt.Sprintf("docker stats on %s: %v", h, err))
					return
				}
				statsMu.Lock()
				stats = append(stats, samples...)
				statsMu.Unlock()
			}(h)
		}
	}
	for _, h := range f.cfg.HostNames() {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			f.sampleHost(ctx, h, now) // once a minute, one exec
		}(h)
	}
	wg.Wait()
	now = now.Add(last)       // what follows is never earlier than what the looks found
	for i, s := range stats { // once every agent's counter has been read
		stats[i] = f.hosts.withCPU(s, now, 2*f.cfg.Thresholds.Tick)
		_ = f.db.AddHostSample(stats[i])
	}
	f.containerSamples(stats)
	f.recordQuota(now)
	f.forgetTools(now)
	f.escalate(ctx, now)
	f.tendShared(now)        // projectnotes.go
	f.tendStanding(ctx, now) // standing.go
	f.alertHeld(ctx, now)
	f.sendHeldAsks(ctx, now) // heldasks.go
	f.probeSandboxes(ctx, now)
	if now.Sub(f.lastRetain) > 24*time.Hour {
		th := f.cfg.Thresholds
		if err := f.db.Retain(now, ledger.Retention{EventsRaw: th.EventsRaw, QuotaRaw: th.QuotaRaw,
			Relays: th.RelayText, HostSamples: th.HostSamples}); err != nil {
			f.Log("ledger: retention: %v", err)
		}
		f.lastRetain = now
	}
	f.scheduleCleanup(ctx, now)
	f.tickProjects(ctx, now) // big.go
	f.tickLinks(ctx, now)    // links.go
}

func (f *Fleet) tickOne(ctx context.Context, name string, now time.Time) {
	lock := f.locks[name]
	lock.Lock()
	defer lock.Unlock()
	b := f.box(name)
	w := f.worker(name)
	o, err := b.Observe(ctx, now)
	f.hosts.readCPU(f.cfg.Agents[w.Agent].Container, o.CPU, now)
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return // fleetd is stopping: the look was cut short, nothing failed
	}
	if err != nil && o.ContainerUp {
		// Could not see inside a running container. Deciding on a blank
		// observation would read as "no session" and restart a healthy agent.
		f.Log("observe %s: %v", name, err)
		f.tickErr(fmt.Sprintf("observe %s: %v", name, err))
		f.event(name, "fleet.observe_failed", "", map[string]string{"error": err.Error()})
		return
	}
	if err != nil && f.linkPending(w.Host) {
		return // links.go: its host's link is still coming up
	}
	if err != nil {
		// Its host did not answer whether the container runs (Observe asks
		// that first): the agent is out of reach, not down.
		host := w.Host
		f.tickErr(fmt.Sprintf("%s does not answer", host))
		if f.State(name).UnreachableSince.IsZero() {
			f.Log("observe %s: %s does not answer: %v", name, host, err)
			f.event(name, "fleet.unreachable", "", map[string]string{"host": host, "error": err.Error()})
		}
		// The host alone: the error names this agent's container, and the
		// host's agents must raise one alert, not one each (firstAlert).
		o = reconcile.Obs{Now: now, Unreachable: host}
	}
	for _, e := range o.Events {
		// fleet.* is fleetd's own record (a secret read, an alert): an agent's
		// hook cannot write one.
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.Event)), "fleet.") {
			f.Log("%s: a hook event of kind %q refused", name, e.Event)
			continue
		}
		var detail string
		if len(e.Raw) > 0 {
			detail = string(e.Raw)
		} else if e.Tool != "" {
			b, _ := json.Marshal(map[string]any{"tool": e.Tool, "ok": e.OK})
			detail = string(b)
		}
		_ = f.db.AddEvent(ledger.Event{Agent: name, At: e.Time(), Kind: e.Event, Session: e.Session, Detail: detail})
	}
	if len(o.Events) > 0 {
		if err := b.AckEvents(ctx); err != nil {
			f.Log("ack events %s: %v", name, err)
		}
	}
	old := f.tickLogin(ctx, name, b, o, now)
	if old.Task == "" && !old.DialogSince.IsZero() { // is anyone waiting for it? (reconcile: deaf)
		if o.Asking, err = f.db.OpenQuestion(name, now.Add(-openQuestionFor)); err != nil {
			f.Log("ledger: questions of %s: %v", name, err)
			o.Asking = true
		}
	}
	if old.Task != "" {
		if o.Owes, err = f.db.Owes(old.Task); err != nil {
			f.Log("ledger: owes %s: %v", old.Task, err)
		}
		if o.Asking, o.AnsweredAt, err = f.db.Asking(old.Task); err != nil {
			f.Log("ledger: asking %s: %v", old.Task, err)
		}
		// An ask blocked on the answer holds its agent's turn open: asking, even
		// before the ledger has the question.
		f.askMu.Lock()
		_, blocked := f.asks[old.Task]
		f.askMu.Unlock()
		o.Asking = o.Asking || blocked
		if !o.Asking && f.cfg.Tasks.CloseAfter() > 0 { // a report that needs something is reminded of (standing.go)
			s := f.standingOf(name, old, now)
			o.Asking = s != nil && s.why == fleetapi.WaitAsks
		}
	}
	o.Sibling = w.Slot > 1
	next, acts := reconcile.Decide(f.cfg.Thresholds, f.sharedQuota(f.sharedCooling(old, now), now), o)
	next = f.sharedQuota(next, now)
	if o.Sibling && o.Unreachable == "" && !o.ContainerUp {
		next = followContainer(next, f.State(w.Agent))
	}
	if !o.Sibling {
		var news []reconcile.Action
		next, news = quotaNews(name, old, next, now)
		acts = append(acts, news...)
	}
	if !old.UnreachableSince.IsZero() && next.UnreachableSince.IsZero() {
		f.event(name, "fleet.reachable", "", map[string]string{"host": w.Host, "after": Dur(now.Sub(old.UnreachableSince))})
	}
	next, acts = retype(next, acts)
	f.archiveWaits.restarted(name, o)
	var done bool
	var untyped []string
	if !rotates(acts) {
		done, untyped = f.execute(ctx, name, b, old, next, acts, now)
	} else if !f.archiveWaits.waiting(name, now) {
		at := time.Now()
		if done, untyped = f.execute(ctx, name, b, old, next, acts, now); done {
			f.archiveWaits.clear(name)
		} else {
			f.archiveWaits.failed(name, o.Proc, now.Add(time.Since(at).Truncate(time.Second)))
		}
	}
	if len(untyped) > 0 {
		next.Untyped, next.UntypedFor = untyped, next.SessionID
	}
	if !done {
		// Keep what was observed, forget what was decided: the next tick
		// decides again from the same place.
		old.Quota, old.Low, old.Reserved, old.Line = next.Quota, next.Low, next.Reserved, next.Line
		old.ContextPct, old.CostUSD = next.ContextPct, next.CostUSD
		next = old
	}
	next.RecordedAt = now
	if o.Attached {
		next.AttachedAt = now
	}
	if o.ContainerUp && o.Unreachable == "" {
		next.Taken = o.Taken
		next = f.draftAlert(ctx, name, next, o, now)
	}
	if next.SessionID != old.SessionID {
		next.Model, next.ModelID = "", "" // another session's: this one's is known once its status line is drawn
	}
	s := o.Status
	known := s != nil && (s.SessionID == "" || s.SessionID == next.SessionID)
	cleared := f.clearSwitch(ctx, name, b, next, o, known, now)
	if known {
		if m := firstNonEmpty(s.Model.DisplayName, s.Model.ID); m != "" {
			was := next.ModelID
			next.Model, next.ModelID = m, s.Model.ID
			next = f.pickedByHand(name, next, was, now)
		}
		if o.ContainerUp && !cleared {
			next = f.applyModel(ctx, name, b, next, next.Model != "", idleSession(next), now)
		}
	}
	if old.SessionID == "" && next.SessionID != "" {
		// What it was given meanwhile is this session's (held.go).
		if err := f.db.ClaimAssigned(ctx, name, next.SessionID, claimWait); err != nil {
			f.Log("ledger: tasks of %s's session: %v", name, err)
			next.SessionID = "" // learned again next tick
		}
	}
	f.setState(next)
	switch next.Phase {
	case reconcile.Standby, reconcile.Waiting, reconcile.Working:
		if o.ContainerUp && next.SessionID != "" { // seen up this tick, with its session
			f.resend(ctx, name, b, now)
		}
	}
	if len(o.Outbox) > 0 {
		f.deliverOutbox(ctx, name, b, o.Outbox, now)
	}
}

// sharedCooling puts a worker in the cooling its account is in: a sibling
// slot hit the rate limit, and every session of the subscription has.
func (f *Fleet) sharedCooling(st reconcile.State, now time.Time) reconcile.State {
	for _, sib := range f.cfg.Siblings(st.Name) {
		s := f.State(sib)
		if s.Phase != reconcile.Cooling || !s.CoolingUntil.After(now) || !s.CoolingUntil.After(st.CoolingUntil) {
			continue
		}
		switch st.Phase {
		case reconcile.Disabled, reconcile.Down, reconcile.CodeMissing:
		default:
			st.Phase, st.CoolingUntil = reconcile.Cooling, s.CoolingUntil
		}
	}
	return st
}

// sharedQuota gives a worker its account's quota: of what its own status line
// last measured and what is known of the account (its other workers' status
// lines, the live reading, the ledger's last value), the newest measurement of
// each window. A status line has the windows as of its session's last turn, so
// an idle session's never stands over a later one, higher or lower.
func (f *Fleet) sharedQuota(st reconcile.State, now time.Time) reconcile.State {
	w, ok := f.cfg.Worker(st.Name)
	if !ok {
		return st
	}
	return f.withQuota(st, f.learnQuota(w.Account, st.Quota, now).Aged(now))
}

// withQuota is a worker's state with its account's quota, and the flags it sets.
func (f *Fleet) withQuota(st reconcile.State, q reconcile.Quota) reconcile.State {
	st.Quota = q
	st.Low = q.FiveHour >= f.cfg.Thresholds.Low5h
	st.Reserved = q.SevenDay >= f.cfg.Thresholds.Reserved7d
	return st
}

// learnQuota adds a measurement to what is known of an account, and returns
// the newest known. One dated after now, by a clock that was wrong, does not
// win, whether it is the new one or the one known.
func (f *Fleet) learnQuota(account string, q reconcile.Quota, now time.Time) reconcile.Quota {
	f.mu.Lock()
	defer f.mu.Unlock()
	q = f.quotas[account].Known(now).Newest(q.Known(now))
	f.quotas[account] = q
	return q
}

// recordQuota ends a tick, once every worker has been looked at: every worker
// of an account gets the account's one value, whichever of them ticked first,
// and the ledger one sample of it, with what measured it. An account that
// neither a status line nor a live reading spoke for this tick has none, nor
// has one whose newest measurement is a live reading of more than ProbeLive
// ago: a row is dated now, and would pass it off as made now.
func (f *Fleet) recordQuota(now time.Time) {
	seen := map[string]bool{}
	var accounts []string
	for _, name := range f.cfg.WorkerNames() {
		w, _ := f.cfg.Worker(name)
		if _, ok := seen[w.Account]; !ok {
			accounts = append(accounts, w.Account)
			seen[w.Account] = false
		}
		st := f.State(name)
		q := f.learnQuota(w.Account, st.Quota, now)
		seen[w.Account] = seen[w.Account] || q.At.Equal(now) || st.Line.Seen.Equal(now)
	}
	for _, name := range f.cfg.WorkerNames() {
		w, _ := f.cfg.Worker(name)
		f.mu.Lock()
		st := f.states[name]
		// In memory only: a save here could undo one made meanwhile. The
		// worker's next tick saves it, and a restart starts from the ledger.
		f.states[name] = f.withQuota(st, f.quotas[w.Account].Aged(now))
		f.mu.Unlock()
	}
	for _, acct := range f.probedAccounts() { // the orchestrator's has no worker
		if _, ok := seen[acct]; !ok {
			accounts = append(accounts, acct)
		}
	}
	for _, acct := range accounts {
		if _, live := f.Probed(acct, now, ProbeLive); !live && !seen[acct] {
			continue // nothing new to record
		}
		f.mu.Lock()
		q := f.quotas[acct].Aged(now)
		f.mu.Unlock()
		if q.Source() == reconcile.SourceProbe && now.Sub(q.At) > ProbeLive || !f.signedOutSince(acct).IsZero() {
			continue
		}
		if err := f.db.AddQuota(ledger.Quota{Account: acct, At: now, FiveHour: q.FiveHour, FiveResets: q.FiveHourResets,
			SevenDay: q.SevenDay, SevenResets: q.SevenDayResets, Source: q.Source()}); err != nil {
			f.Log("ledger: quota %s: %v", acct, err)
		}
	}
}

// ledgerQuotas is each account's last value in the ledger, as measured when
// it was written: it had taken in every status line of that moment.
func ledgerQuotas(db *ledger.DB) (map[string]reconcile.Quota, error) {
	latest, err := db.LatestQuota()
	if err != nil {
		return nil, err
	}
	out := map[string]reconcile.Quota{}
	for acct, q := range latest {
		out[acct] = reconcile.Quota{FiveHour: q.FiveHour, FiveHourResets: q.FiveResets, FiveHourAt: q.At, FiveHourSource: q.Source,
			SevenDay: q.SevenDay, SevenDayResets: q.SevenResets, SevenDayAt: q.At, SevenDaySource: q.Source, At: q.At}
	}
	return out, nil
}

// followContainer is a sibling slot's state while its container is not
// running: slot 1's phase (down, or restarting for its code share), and how
// long that has gone on, so that waits on the sibling give up when slot 1's
// would and not before.
func followContainer(st, first reconcile.State) reconcile.State {
	switch first.Phase {
	case reconcile.Down, reconcile.CodeMissing:
		st.Phase = first.Phase
	}
	st.StartTried, st.StartFailing, st.CodeMissingSince = first.StartTried, first.StartFailing, first.CodeMissingSince
	return st
}

// outboxGiveUp is how long a queued message is tried before it is dropped
// and you are told.
const outboxGiveUp = time.Hour

// deliverOutbox sends what the agent queued while fleetd did not answer, as
// the agent's — whatever the file says it is from — and removes each once it
// is sent. One that cannot go now stays and is tried next tick, however long
// that takes (you are told once, after Thresholds.HeldAlertAfter); one to
// nobody fleetd knows is dropped, and you are told.
func (f *Fleet) deliverOutbox(ctx context.Context, name string, b Box, msgs []reconcile.Outboxed, now time.Time) {
	var gone []string
	for _, m := range msgs {
		at := m.At
		if at.IsZero() || at.After(now) {
			at = now
		}
		text := m.Text
		if m.Kind == "" || m.Kind == ledger.KindReport { // its agent has gone on, so there is no one to send it back to: only noted
			note, err := f.checkReport(ctx, name, m.To, text, false, now) // rules.go
			if err != nil {
				f.Log("outbox %s → %s: its report was not checked: %v", name, m.To, err)
			}
			text += own(note)
		}
		err := f.deliverMsg(ctx, name, m.To, text, "", m.Kind, at, true)
		var held *Held
		f.event(name, "fleet.outbox", "", map[string]any{"to": m.To, "queued_at": at, "delivered": err == nil, "held": errors.As(err, &held)})
		key := name + "/" + m.File
		switch {
		case err == nil, held != nil, lost(err): // held: on the ledger now, and fleetd's to send
			f.tellLost(ctx, name, m.To, "", err, now)
			gone = append(gone, m.File)
			delete(f.outboxAlerted, key)
		case errors.Is(err, errNoOrchestrator): // the agent's to put right, and no person's
			gone = append(gone, m.File)
			delete(f.outboxAlerted, key)
			f.logErr("telling "+name, f.send(ctx, fleetdAgent, name, own(fmt.Sprintf("[fleetd] Your message to %s was not delivered: %v. It said: %s", m.To, err, clip(m.Text, 600))), noTask, now))
		case m.To != f.cfg.Orchestrator.Name && !f.inbox(m.To) && f.known(m.To) != nil:
			gone = append(gone, m.File)
			delete(f.outboxAlerted, key)
			f.alert(ctx, name, fmt.Sprintf("%s's message to %s, queued while fleetd was away, could not be delivered: %v", name, m.To, err))
		default:
			f.Log("outbox %s → %s: %v; trying again next tick", name, m.To, err)
			if now.Sub(at) >= f.cfg.Thresholds.HeldAlertAfter && !f.outboxAlerted[key] {
				f.outboxAlerted[key] = true
				f.alert(ctx, name, fmt.Sprintf("%s's message to %s has been queued %s and cannot be sent yet (%v); it stays queued", name, m.To, Dur(now.Sub(at)), err))
			}
		}
	}
	if len(gone) > 0 {
		if err := b.AckOutbox(ctx, gone); err != nil {
			f.Log("ack outbox %s: %v", name, err)
		}
	}
}

// configureGit sets the git options of the whole process; the tests, which build many Fleets, turn it off.
var configureGit = safegit.Configure

// gitOptions are safegit's options for this Fleet.
func (f *Fleet) gitOptions() safegit.Options {
	untrusted, gitbox, _ := gitSandbox(f.cfg)
	return safegit.Options{
		Alert:   f.gitRefused,
		Warn:    func(repo, why string) { f.Log("git: %s: %s", repo, why) },
		Trusted: f.repoTrusted, Protocols: f.cfg.Git.AllowProtocols,
		Untrusted: untrusted, Box: gitbox,
	}
}

// alert tells you, on your phone, and records it.
func (f *Fleet) alert(ctx context.Context, name, text string) {
	f.Log("%s", text)
	if f.notify != nil {
		if err := f.notify.Notify(ctx, text); err != nil {
			f.Log("alert %s: %v", name, err)
		}
	}
	f.event(name, "fleet.alert", "", map[string]string{"text": text})
}

// alertPauses is how long after a notice did not go out it is tried again: one that arrives although the way there
// answers with an error must not come every few minutes. After the last try it is given up.
var alertPauses = [...]time.Duration{2 * time.Minute, 2 * time.Minute, 30 * time.Minute, 2 * time.Hour, 2 * time.Hour, 2 * time.Hour, 2 * time.Hour}

// alertStale is after how long without a try the tries of a notice are of an earlier one.
const alertStale = 24 * time.Hour

// alertOut is alert for what must not be lost: false when it did not go out and is to be tried again, which may be at
// every call: key names the notice, and its pauses are kept here. True also once it is given up.
func (f *Fleet) alertOut(ctx context.Context, name, key string, now time.Time, text string) bool {
	tries, again, err := f.db.AlertTries(key)
	f.logErr("ledger: the tries of a notice", err)
	if now.Sub(again) > alertStale {
		tries, again = 0, time.Time{}
	}
	if now.Before(again) {
		return false
	}
	f.Log("%s", text)
	if f.notify != nil {
		nctx, cancel := context.WithTimeout(ctx, f.alertWait) // the CLI, used without a token, has no limit of its own
		defer cancel()
		if err := f.notify.Notify(nctx, text); err != nil {
			if ctx.Err() != nil { // fleetd stops: no try of the notice's
				return false
			}
			if tries < len(alertPauses) {
				f.Log("alert %s: %v; trying again in %s", name, err, Dur(alertPauses[tries]))
				f.logErr("ledger: the tries of a notice", f.db.SetAlertTries(key, tries+1, now.Add(alertPauses[tries])))
				return false
			}
			f.Log("alert %s: %v; given up after %d tries", name, err, tries+1)
		}
	}
	if tries > 0 {
		f.logErr("ledger: the tries of a notice", f.db.SetAlertTries(key, 0, time.Time{}))
	}
	f.event(name, "fleet.alert", "", map[string]string{"text": text})
	return true
}

// alertHeld tells you, once per message, of one held for a receiver longer
// than Thresholds.HeldAlertAfter. It stays held: nothing is dropped.
func (f *Fleet) alertHeld(ctx context.Context, now time.Time) {
	long, err := f.db.HeldBefore(now.Add(-f.cfg.Thresholds.HeldAlertAfter))
	if err != nil {
		f.Log("ledger: held relays: %v", err)
		return
	}
	orch, asked := f.cfg.Orchestrator.Name, map[int64]bool{} // the questions that escalate gives the orchestrator (ask.go)
	if !f.AgentQuestionsToPeople() {
		qs, err := f.db.HeldQuestions(orch)
		if err != nil {
			f.Log("ledger: questions held for an agent: %v", err)
			return
		}
		for _, q := range qs {
			asked[q.ID] = true
		}
	}
	for _, r := range long {
		if f.cfg.Orchestrator.None && f.known(r.To) != nil {
			continue // kept for an orchestrator of before
		}
		_, agent := f.cfg.Worker(r.From)
		agent = agent && !f.AgentQuestionsToPeople() // no person hears of an agent's message
		if agent && (asked[r.ID] || r.About != 0 || r.To == orch) {
			continue // the orchestrator is told, and when it is off the app says so (QuestionsAdrift)
		}
		what := "a message from " + r.From
		if r.Task != "" {
			what = "the message on task " + r.Task + " from " + r.From
		}
		why, waiting := f.heldFor(r.To)
		text := fmt.Sprintf("%s to %s has been held %s: %s. %s for %s and will be delivered, in order, once it can take messages",
			what, r.To, Dur(now.Sub(r.At)), why, waiting, r.To)
		if !agent {
			f.alert(ctx, r.To, text)
		} else if e := f.noteOrchestrator(ctx, r.From, text, now); e != nil {
			f.Log("tell %s of held relay %d: %v; trying again next tick", orch, r.ID, e)
			continue
		}
		if e := f.db.AlertedRelay(r.ID); e != nil {
			f.Log("ledger: alerted relay %d: %v", r.ID, e)
		}
	}
}

// heldFor says why a receiver's messages are held, and how many wait. The
// oldest is the one that is tried, so its reason is the reason.
func (f *Fleet) heldFor(to string) (why, waiting string) {
	pend, err := f.db.Pending(to, time.Time{})
	if err != nil {
		f.Log("ledger: pending relays to %s: %v", to, err)
	}
	why, waiting = "the reason was not recorded", "1 message waits"
	if n := len(pend); n > 1 {
		waiting = fmt.Sprintf("%d messages wait", n)
	}
	if no := f.unable(to); no != nil {
		why = no.Error()
	} else if len(pend) > 0 && pend[0].Why != "" {
		why = pend[0].Why
	}
	return why, waiting
}

// lost says a message's delivery is over without it having arrived: it went
// to another session, or the relay's model does not send its words.
func lost(err error) bool {
	return errors.Is(err, agent.ErrWrongSession) || errors.Is(err, agent.ErrOtherWords)
}

// wentAstray tells you of a message that is lost: it landed in another session
// than its receiver's (agent.ErrWrongSession) and could land there again, or
// its words are none that a relay's model copies (agent.ErrOtherWords).
func (f *Fleet) wentAstray(ctx context.Context, from, to string, err error) {
	text := fmt.Sprintf("a message from %s to %s went to another session and is not sent again: %v", from, to, err)
	if errors.Is(err, agent.ErrOtherWords) {
		text = fmt.Sprintf("a message from %s to %s could not be delivered as it was written and is not sent again: %v", from, to, err)
	}
	if _, agent := f.cfg.Worker(from); !agent || f.AgentQuestionsToPeople() {
		f.alert(ctx, to, text)
		return
	}
	f.Log("%s", text)
	f.event(to, "fleet.astray", "", map[string]string{"text": text})
	if to == f.cfg.Orchestrator.Name {
		return // a note to it could go the same way: its sender is told (tellLost)
	}
	// Kept for the next tick (resend) and not sent here: the caller may hold the lock of the orchestrator's session.
	if orch := f.cfg.Orchestrator.Name; orch != "" {
		id, e := f.db.BeginRelay(ledger.Relay{From: from, To: orch, Text: "fleetd: " + f.redactSecrets(text), Kind: ledger.KindProgress, At: time.Now()})
		if e == nil {
			e = f.db.HoldRelay(id)
		}
		f.logErr("ledger: what went astray, for the orchestrator", e)
	}
}

// noteOrchestrator tells the orchestrator what became of an agent's message, in the agent's name: so it rings no phone
// either while it is held for an orchestrator that is off.
func (f *Fleet) noteOrchestrator(ctx context.Context, from, text string, now time.Time) error {
	orch := f.cfg.Orchestrator.Name
	if orch == "" {
		f.Log("no orchestrator to tell: %s", text)
		return nil
	}
	err := f.deliverMsg(ctx, from, orch, "fleetd: "+text, noTask, ledger.KindProgress, now, true)
	var held *Held
	if errors.As(err, &held) || lost(err) {
		return nil
	}
	return err
}

// tellLost tells the sender of a message that is lost, when nobody waits for
// the answer of the send. It only files that: the caller may hold a send lock.
func (f *Fleet) tellLost(ctx context.Context, from, to, task string, err error, now time.Time) {
	unheard := to == f.cfg.Orchestrator.Name && !f.AgentQuestionsToPeople() // wentAstray tells nobody else of it
	if from == fleetdAgent || from == ledger.Operator || !errors.Is(err, agent.ErrOtherWords) && !unheard {
		return // you were alerted, or the orchestrator is told
	}
	text := own(fmt.Sprintf("[fleetd] Your message to %s could not be delivered as you wrote it and is not sent again: %v. Write it again in plainer or fewer words, or as a file.", to, err))
	if f.inbox(from) {
		f.logErr("telling "+from, f.deliverMsg(ctx, fleetdAgent, from, text, task, ledger.KindFYI, now, true))
		return
	}
	id, e := f.db.BeginRelay(ledger.Relay{From: fleetdAgent, To: from, Task: task, Text: string(f.seal(text)), Kind: ledger.KindFYI, At: now})
	if e == nil {
		e = f.db.HoldRelay(id)
	}
	f.logErr("telling "+from, e)
}

// resendNote heads a message sent again because fleetd stopped while it was
// on its way: it may have arrived after all. heldNote heads one fleetd kept
// while the receiver could not take it.
const (
	resendNote = "[fleetd restarted while it was delivering this message, so it is sent again. If you already have it, ignore this copy.]\n"
	heldNote   = "[fleetd could not reach you when this was sent (%s), so it comes now. If you already have it, ignore this copy.]\n"
)

// resendEvery is how long a receiver whose pending messages did not go out
// is left before they are tried again, doubled for each failure in a row up
// to resendMax: a receiver that is down is not tried every tick.
const (
	resendEvery = 30 * time.Second
	resendMax   = 5 * time.Minute
)

// resend sends the receiver what is pending for it — what a previous fleetd
// stopped in the middle of sending, and what was held while it could not be
// reached — oldest first. A message that does not get through stops the
// rest, to keep their order, and is tried again a little later.
func (f *Fleet) resend(ctx context.Context, name string, b Box, now time.Time) {
	mu := f.sendLock(name)
	if !mu.TryLock() {
		return // a send to it is under way, and sends what is pending first
	}
	defer mu.Unlock()
	if !f.signedOutSince(f.worker(name).Account).IsZero() {
		return // nothing gets through: kept until its login works
	}
	if f.reopeningOn(name) != "" {
		return // its session is about to be replaced (reopen_task.go)
	}
	f.mu.Lock()
	failed, fails := f.resendFailed[name], f.resendFails[name]
	f.mu.Unlock()
	if now.Sub(failed) < min(resendEvery<<min(fails, 4), resendMax) {
		return
	}
	_ = f.flush(ctx, name, b, now)
}

// claimWait is how long a tick waits for the ledger to file a new session's
// tasks; the next tick tries again.
const claimWait = 200 * time.Millisecond

// unsentTries is how many relays may end before their model sent a message
// (agent.ErrUnsent) until it is given up, for the messages behind it wait. All
// from the second on carry a file's name where one can be laid down, which
// takes a model seconds: when they fail too, the API is slow or a file was not
// possible. At a try every resendMax and the 75 s one may take, it is more than
// two hours: longer than most slow spells, and an hour after you were told
// that it is held (Thresholds.HeldAlertAfter).
const unsentTries = 24

// flush sends the receiver's pending messages, oldest first, each tried once,
// until one does not get through: its error is returned. A message stays
// pending, however old, until it is delivered or its task closes (Pending);
// you are told when one has waited long (alertHeld). The caller holds the
// receiver's send lock.
func (f *Fleet) flush(ctx context.Context, name string, b Box, now time.Time) error {
	pend, err := f.db.Pending(name, time.Time{})
	if err != nil {
		f.Log("ledger: pending relays to %s: %v", name, err)
		return nil
	}
	for _, r := range pend {
		if on, err := f.db.StillPending(r.ID); err == nil && !on {
			continue // answered or closed while those before it went
		}
		if r.From != fleetdAgent && r.From != ledger.Operator {
			if rt := f.reviewing(name); rt != "" { // held before the pick, it would reach the reviewer's fresh session
				if e := f.db.EndRelay(r.ID, fmt.Errorf("%w: %s is reviewing a merge", ErrRefused, name)); e != nil {
					f.Log("ledger: end relay %d: %v", r.ID, e)
				}
				continue
			}
		}
		if no := f.overtakenHeld(ctx, r, name); no != nil {
			if e := f.db.EndRelay(r.ID, no); e != nil {
				f.Log("ledger: end relay %d: %v", r.ID, e)
			}
			continue
		}
		note := resendNote
		if r.Error == ledger.Held {
			note = fmt.Sprintf(heldNote, r.At.UTC().Format("15:04 UTC"))
		}
		rctx, cancel := context.WithTimeout(ctx, f.holdAfter)
		line, text := r.Writer, sealed(r.Text)
		if line == "" && r.From != fleetdAgent { // kept by a fleetd that did not seal yet
			line, text = f.Writer(ctx, r.From, now), f.seal(r.Text)
		}
		if r.Unsent > 0 {
			rctx = agent.AsFile(rctx)
		}
		err := hand(rctx, b, name, r.From, line, sealed(note)+text)
		cancel()
		f.relayLogin(ctx, name, err, now)
		if errors.Is(err, agent.ErrUnsent) {
			f.logErr("relay to "+name, f.db.CountUnsent(r.ID))
			if n := r.Unsent + 1; n >= unsentTries {
				err = fmt.Errorf("%w, in %d tries: %w", agent.ErrOtherWords, n, err)
			}
		}
		detail := map[string]any{"relay": r.ID, "task": r.Task, "from": r.From, "delivered": err == nil, "held": r.Error == ledger.Held}
		if err != nil {
			detail["error"] = err.Error()
		}
		f.event(name, "fleet.resent", "", detail)
		if lost(err) {
			f.logErr("relay to "+name, f.db.EndRelay(r.ID, err))
			f.wentAstray(ctx, r.From, name, err)
			f.tellLost(ctx, r.From, name, r.Task, err, now)
			continue
		}
		down := f.unable(name) != nil
		f.mu.Lock()
		if err == nil {
			delete(f.resendFails, name)
			delete(f.resendFailed, name)
		} else {
			// A failure while the receiver is known to be unreachable or
			// down says nothing about the message: it only waits.
			if !down {
				f.resendFails[name]++
			}
			f.resendFailed[name] = now
		}
		f.mu.Unlock()
		if err == nil {
			if e := f.db.EndRelay(r.ID, nil); e != nil {
				f.Log("ledger: end relay %d: %v", r.ID, e)
			} else if e := f.db.StampDelivered(r.ID, now); e != nil {
				f.Log("ledger: stamp relay %d: %v", r.ID, e)
			}
			if no := f.takeBack(ctx, r.From, name, r.Task, f.overtakenHeld(asLanded(ctx), r, name), now); no != nil {
				f.Log("relay %d: %v", r.ID, no)
			}
			continue
		}
		if e := f.db.HoldRelayWhy(r.ID, err); e != nil { // an interrupted one too: tried again, like a held one
			f.Log("ledger: hold relay %d: %v", r.ID, e)
		}
		return err
	}
	return nil
}

// sendLock is the receiver's send lock (sendMus); a receiver fleetd does not
// know shares one.
func (f *Fleet) sendLock(name string) *sync.Mutex {
	if mu, ok := f.sendMus[name]; ok {
		return mu
	}
	return f.sendMus[""]
}

// execute runs one tick's actions. It reports false when an action that
// changes sessions failed, so the decision is retried rather than recorded. untyped is the prompts a dialog in the
// pane kept out.
func (f *Fleet) execute(ctx context.Context, name string, b Box, old, next reconcile.State, acts []reconcile.Action, now time.Time) (ok bool, untyped []string) {
	keep := func(text string, err error) error {
		if errors.Is(err, agent.ErrDialog) {
			untyped = append(untyped, text)
		}
		return err
	}
	for _, a := range acts {
		var err error
		switch a.Kind {
		case reconcile.Start:
			err = b.Start(ctx)
			f.event(name, "fleet.container_start", "", map[string]string{"docker_error": a.Reason})
		case reconcile.Restart:
			err = b.Restart(ctx, a.Session)
			f.event(name, "fleet.restart", a.Session, nil)
		case reconcile.Rotate:
			if err = f.rotate(ctx, name, b, old, a, now); err != nil {
				f.event(name, "fleet.archive_failed", a.Session, map[string]string{"error": err.Error(), "reason": a.Reason})
				f.Log("rotate %s: %v", name, err)
				return false, nil
			}
		case reconcile.ArchiveStray:
			stray := name + " " + a.Session
			if f.archiveWaits.waiting(stray, now) {
				continue
			}
			at := time.Now()
			m, aerr := f.archiveSession(ctx, name, b, old, a.Session, "", reconcile.ReasonStray, now)
			if aerr != nil {
				f.archiveWaits.failed(stray, "", now.Add(time.Since(at).Truncate(time.Second)))
				f.event(name, "fleet.archive_failed", a.Session, map[string]string{"error": aerr.Error(), "reason": a.Reason})
				continue // a stray is retried later; the agent's own decision stands
			}
			f.archiveWaits.clear(stray)
			if err = b.StopPID(ctx, a.PID); err == nil && m != nil && f.settle(ctx, name, b, old, a.Session, "", reconcile.ReasonStray, m, now) {
				err = b.DeleteTranscript(ctx, a.Session)
			}
			f.reap(ctx, name, b, a.Session)
			f.event(name, "fleet.stray_archived", a.Session, map[string]any{"pid": a.PID})
		case reconcile.Compact:
			err = keep("/compact", b.Prompt(ctx, "/compact"))
			f.event(name, "fleet.compact", a.Session, nil)
		case reconcile.Prompt:
			if a.Reason == reconcile.PromptResume {
				a.Text += f.resumeNote(ctx, name, b, a.Task)
			}
			err = keep(a.Text, b.Prompt(ctx, a.Text))
			f.event(name, "fleet.prompt", "", map[string]string{"text": a.Text})
		case reconcile.Push:
			if f.push != nil {
				err = f.push.Push(ctx, a.Event, name, a.Text, next)
			}
			f.event(name, a.Event, "", map[string]string{"text": a.Text})
		case reconcile.Alert:
			if f.notify != nil && f.firstAlert(a.Text, now) {
				err = f.notify.Notify(ctx, a.Text)
			}
			f.event(name, "fleet.alert", "", map[string]string{"text": a.Text})
		}
		if err != nil {
			f.Log("%s %s: %v", a.Kind, name, err)
		}
	}
	if next.Phase == reconcile.Disabled && old.Phase != reconcile.Disabled {
		w := f.worker(name)
		_ = f.db.UpsertAgent(ledger.Agent{Name: name, Host: w.Host, Account: w.Account, Models: w.Models,
			Container: w.Container, Enabled: false, Reason: next.DisabledReason})
	}
	return true, untyped
}

// retype puts the prompts a dialog kept out of this same session before the tick's own.
func retype(next reconcile.State, acts []reconcile.Action) (reconcile.State, []reconcile.Action) {
	texts := next.Untyped
	same := next.UntypedFor == next.SessionID
	next.Untyped, next.UntypedFor = nil, ""
	if !same {
		return next, acts
	}
	var again []reconcile.Action
	for _, t := range texts {
		if !slices.ContainsFunc(acts, func(a reconcile.Action) bool { return a.Kind == reconcile.Prompt && a.Text == t }) {
			again = append(again, reconcile.Action{Kind: reconcile.Prompt, Text: t})
		}
	}
	return next, append(again, acts...)
}

// rotate ends the agent's session — archived and verified first — and starts
// a fresh one. Its tasks' worktrees then go (taskEnded).
func (f *Fleet) rotate(ctx context.Context, name string, b Box, st reconcile.State, a reconcile.Action, now time.Time) error {
	m, err := f.archiveSession(ctx, name, b, st, a.Session, a.Task, a.Reason, now)
	if err != nil {
		return err
	}
	if err := b.Fresh(ctx); err != nil {
		return err
	}
	f.event(name, "fleet.rotate", a.Session, map[string]string{"reason": a.Reason, "task": a.Task})
	f.reap(ctx, name, b, a.Session)
	if a.Task != "" && a.Reason != reconcile.ReasonTaskDone {
		if err := f.db.CloseTask(a.Task, now, a.Reason, "", ""); err == nil {
			f.planTaskClosed(a.Task, a.Reason, now) // projects.go
		}
	}
	if m == nil {
		return nil
	}
	if !f.settle(ctx, name, b, st, a.Session, a.Task, a.Reason, m, now) {
		return nil // the transcript stays in the container; nothing is lost
	}
	if err := b.DeleteTranscript(ctx, a.Session); err != nil {
		f.Log("delete transcript %s/%s: %v", name, a.Session, err)
	}
	f.taskEnded(ctx, name, a.Task, m, now)
	return nil
}

// removePerRotate is how many safe worktrees one rotation removes, each
// within removeTimeout.
const (
	removePerRotate = 4
	removeTimeout   = 45 * time.Second
)

// reap ends what a session that is gone left running: a job it detached, a
// server it started. Nothing of it belongs to the agent's next task.
func (f *Fleet) reap(ctx context.Context, name string, b Box, sid string) {
	if sid == "" {
		return
	}
	n, err := b.KillSessionProcs(ctx, sid)
	if err != nil {
		f.Log("reap %s/%s: %v", name, sid, err)
	}
	if n > 0 {
		f.event(name, "fleet.reaped", sid, map[string]int{"processes": n})
	}
}

// settle runs once a session is stopped, before its transcript is deleted: a
// message can land between the archive and the kill. If the transcript moved,
// it is archived again; if that cannot be proven, it reports false and the
// transcript is kept.
func (f *Fleet) settle(ctx context.Context, name string, b Box, st reconcile.State, sid, task, reason string, m *archive.Manifest, now time.Time) bool {
	h, err := b.HashTranscript(ctx, sid)
	if err != nil {
		return false
	}
	if h == m.SHA256 {
		return true
	}
	m2, err := f.archiveSession(ctx, name, b, st, sid, task, reason, now)
	if err != nil || m2 == nil {
		f.event(name, "fleet.late_archive_failed", sid, map[string]string{"error": fmt.Sprint(err)})
		return false
	}
	// The ledger now points at m2; m is the same transcript cut short.
	if ok, err := archive.Supersede(f.archiveRoot(), m.ID, m2.ID); err != nil || !ok {
		f.Log("%s: kept %s beside %s (superseded=%v): %v", name, m.ID, m2.ID, ok, err)
	}
	return true
}

// archiveSession archives one session and records it in the ledger. A
// session with no transcript (it never had a turn) returns a nil manifest.
func (f *Fleet) archiveSession(ctx context.Context, name string, b Box, st reconcile.State, sid, task, reason string, now time.Time) (*archive.Manifest, error) {
	if sid == "" {
		return nil, nil
	}
	a := f.worker(name)
	m, err := archive.Archive(ctx, b, f.archiveRoot(), archive.Info{Agent: name, Host: a.Host, Account: a.Account,
		SessionID: sid, Name: name, Task: task, Reason: reason, At: now})
	if errors.Is(err, agent.ErrNoTranscript) {
		_ = f.db.EndSession(ledger.Session{ID: sid, Agent: name, Task: task, Ended: now, Reason: reason})
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	wts, _ := json.Marshal(m.Worktrees)
	if err := f.db.EndSession(ledger.Session{ID: sid, Agent: name, Task: task, Started: m.Started, Ended: now,
		Reason: reason, Turns: m.Turns, Input: m.Usage.Input, Output: m.Usage.Output, CacheRead: m.Usage.CacheRead,
		CacheCreation: m.Usage.CacheCreation, CostUSD: m.CostUSD, PeakContext: st.ContextPct, Cwd: m.Cwd,
		Worktrees: string(wts), ArchiveID: m.ID}); err != nil {
		f.Log("ledger: end session %s: %v", sid, err)
	}
	f.event(name, "fleet.archive", sid, map[string]any{"id": m.ID, "kept_worktrees": len(m.KeptWorktrees())})
	return m, nil
}

// ErrNoTask is a wait on a task the ledger has never heard of.
var ErrNoTask = errors.New("no task")

// IsWorker reports whether a name is a worker of the config: an agent, or a
// slot of it that exists.
func (f *Fleet) IsWorker(name string) bool { _, ok := f.cfg.Worker(name); return ok }

// known checks that a name is a worker's: an agent's, or one of its slots
// (agent-03:2).
func (f *Fleet) known(name string) error {
	if _, ok := f.cfg.Worker(name); !ok {
		return fmt.Errorf("no agent named %q", name)
	}
	return nil
}

// Assign records that an agent was given a task. The orchestrator calls this
// (fleetctl assign) when it messages an agent with work.
func (f *Fleet) Assign(ctx context.Context, name, task, from, brief string, now time.Time) error {
	return f.assignBy(ctx, name, task, from, brief, now, nil)
}

// AssignFree is Assign for a caller who may not take an agent from anyone's
// work: only an agent a run could go to, and only a task id that is new or
// from's own. Its own open task on that agent may be assigned again.
func (f *Fleet) AssignFree(ctx context.Context, name, task, from, brief string, now time.Time) error {
	return f.assignBy(ctx, name, task, from, brief, now, func() error {
		t, err := f.db.Task(task)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && t.Assigner != from {
			return fmt.Errorf("%w: task id %s is taken: use another", ErrForbidden, task)
		}
		if err != nil || t.Agent != name || !t.Closed.IsZero() {
			for _, c := range f.pickWith("", from, "", nil, nil, now).Candidates {
				if c.Agent == name && !c.Eligible && !c.taken && c.Why != notLent {
					return fmt.Errorf("%w: %s is not free: %s", ErrConflict, name, c.Why)
				}
			}
		}
		return nil
	})
}

// assignBy records and delivers an assignment. free, when not nil, says
// whether the agent and the id may be taken; it is asked and they are taken in
// one step, as in place, so of two at once the operator's is what stays.
func (f *Fleet) assignBy(ctx context.Context, name, task, from, brief string, now time.Time, free func() error) error {
	if err := f.known(name); err != nil {
		return err
	}
	if project, ok := f.db.TaskProject(task); ok && project != "" {
		if err := f.ProjectWritable(project); err != nil {
			return err
		}
	}
	if err := func() error {
		f.runMu.Lock()
		defer f.runMu.Unlock()
		if free != nil {
			if err := free(); err != nil {
				return err
			}
		}
		if err := f.assign(name, task, from, now); err != nil {
			return err
		}
		// Only the full scope assigns: its task is admin work (adminWork).
		return f.db.SetTaskAdminWork(task, f.adminWork(name, from))
	}(); err != nil {
		return err
	}
	superseded := func() error {
		if t, err := f.db.Task(task); free != nil && (err != nil || t.Assigner != from || t.Agent != name || !t.Closed.IsZero()) {
			return fmt.Errorf("%w: %s was given other work before this reached it", ErrConflict, name)
		}
		return nil
	}
	if err := superseded(); err != nil {
		return err
	}
	// It gives no skills, so the previous task's go (giveSkills).
	if err := f.giveSkills(ctx, name, task, nil); err != nil {
		return err
	}
	if strings.TrimSpace(brief) == "" {
		return nil
	}
	f.modelWhenIdle(ctx, name)
	if f.beforeBrief != nil {
		f.beforeBrief()
	}
	if err := superseded(); err != nil { // its skills took a while
		return err
	}
	return f.send(asBrief(ctx, from), from, name, brief, task, now)
}

func (f *Fleet) assign(name, task, from string, now time.Time) error {
	if err := f.known(name); err != nil { // the ledger's agent (reopen) may be gone from fleet.yaml
		return err
	}
	if err := checkTaskID(task); err != nil {
		return err
	}
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	defer f.heldChanged(name) // held.go: once the ledger has it
	st := f.State(name)
	if !st.SignedOut.IsZero() {
		return fmt.Errorf("%w: %s is %s", ErrConflict, name, fleetapi.SignedOutNote(st.SignedOut))
	}
	if st.Phase == reconcile.Disabled {
		return fmt.Errorf("%s is disabled (%s)", name, st.DisabledReason)
	}
	if st.Task != task {
		st.ModelHand, st.ModelHandSession, st.ModelHandWant = "", "", "" // picked for what came before
	}
	st.Task, st.Done, st.DoneAt, st.NudgedAt, st.LastBusy = task, false, time.Time{}, time.Time{}, now
	f.setState(st)
	// New work supersedes the agent's open tasks. Its session goes on (it is
	// still the agent's), so nothing is archived or rotated.
	old, err := f.db.SupersedeOpen(name, task, now)
	for _, id := range old {
		f.event(name, "fleet.superseded", st.SessionID, map[string]string{"task": id, "by": task})
		f.planTaskClosed(id, "superseded", now) // projects.go
	}
	if err != nil {
		return err
	}
	f.event(name, "fleet.assign", st.SessionID, map[string]string{"task": task, "from": from})
	if err := f.db.OpenTask(task, name, from, now); err != nil {
		return err
	}
	f.endGrantsAhead(task, from, now) // secrets.go
	return nil
}

// Done records a task's end; the agent's session is archived and replaced
// with a fresh one on the next idle tick. One task, one session.
func (f *Fleet) Done(name, task, outcome, branch, pr string, now time.Time) error {
	if name == "" {
		var err error
		if name, err = f.taskOwner(task); err != nil {
			return err
		}
	}
	if err := f.known(name); err != nil {
		return err
	}
	if err := f.parkedErr(name, task); err != nil { // projects.go
		return err
	}
	if t, err := f.db.Task(task); err == nil && t.AutoClosed && !t.Closed.IsZero() {
		// Closed by itself already (standing.go): its agent has been let go, and
		// what it does now is not this task's to end. Only the record changes.
		if err := f.db.CloseTask(task, t.Closed, cmp.Or(outcome, "done"), branch, pr); err != nil {
			return err
		}
		f.planTaskClosed(task, cmp.Or(outcome, "done"), now)
		return nil
	}
	for _, n := range f.syncBack(context.Background(), name, cmp.Or(task, f.State(name).Task), branch) { // syncback.go
		f.Log("done %s: %s", name, n)
	}
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	st := f.State(name)
	if task == "" {
		task = st.Task
	}
	if st.Task == "" {
		st.Task = task
	}
	st.Done, st.DoneAt = true, now
	if st.Phase == reconcile.Waiting {
		st.Phase = reconcile.Standby // the task is closed now; only the rotation waits for the idle tick
	}
	f.setState(st)
	f.event(name, "fleet.done", st.SessionID, map[string]string{"task": task, "outcome": outcome})
	if f.soonEvery > 0 {
		go f.rotateSoon(name)
	}
	if task == "" {
		return nil
	}
	if outcome == "" {
		outcome = "done"
	}
	if err := f.db.CloseTask(task, now, outcome, branch, pr); err != nil {
		return err
	}
	f.planTaskClosed(task, outcome, now) // projects.go
	return nil
}

// rotateSoon looks at an agent whose task is done every soonEvery, for two
// minutes or until it has rotated: done usually lands while the agent writes
// its last words, and the agent is out of the pool until its fresh session is
// up — the next tick could be thirty seconds away.
func (f *Fleet) rotateSoon(name string) {
	for i := 0; i < int(2*time.Minute/f.soonEvery); i++ {
		time.Sleep(f.soonEvery)
		if !f.State(name).Done {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*f.cfg.Thresholds.Tick)
		f.tickOne(ctx, name, time.Now())
		cancel()
	}
}

// Close records a task's end and leaves the agent's session alone: nothing is
// archived or rotated. For a task the agent has already moved on from, or
// one it should finish and keep its context after. Closing the agent's
// current task leaves it with none.
func (f *Fleet) Close(name, task, outcome, branch, pr string, now time.Time) error {
	return f.closeTask(name, task, outcome, branch, pr, false, now)
}

// closeTask is Close. goesOn only frees the agent, for a task whose run takes it to the next one: nobody hears of a
// close, and the grants to the task stay.
func (f *Fleet) closeTask(name, task, outcome, branch, pr string, goesOn bool, now time.Time) error {
	if name == "" {
		var err error
		if name, err = f.taskOwner(task); err != nil {
			return err
		}
	}
	if err := f.known(name); err != nil {
		return err
	}
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	st := f.State(name)
	if task == "" {
		task = st.Task
	}
	if task == "" {
		return fmt.Errorf("%s has no open task to close (name one with --task)", name)
	}
	if outcome == "" {
		outcome = "done"
	}
	if st.Task == task {
		st.Task = ""
		if st.Phase == reconcile.Waiting {
			st.Phase = reconcile.Standby // its task is closed; nothing waits for the tick
		}
		f.setState(st)
	}
	if goesOn {
		return f.db.PassTask(task, now)
	}
	f.attached.Delete(task)
	f.event(name, "fleet.close", st.SessionID, map[string]string{"task": task, "outcome": outcome})
	if err := f.db.CloseTask(task, now, outcome, branch, pr); err != nil {
		return err
	}
	f.planTaskClosed(task, outcome, now) // projects.go
	return nil
}

// Enable clears a disabled agent, once you have fixed its subscription:
// every slot of it, since they share the subscription.
func (f *Fleet) Enable(name string) error {
	if err := f.known(name); err != nil {
		return err
	}
	f.liftLogin(f.worker(name).Account)
	for _, n := range append([]string{name}, f.cfg.Siblings(name)...) {
		f.enable(n)
	}
	return nil
}

func (f *Fleet) enable(name string) {
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	st := f.State(name)
	if st.Phase == reconcile.Disabled {
		st.Phase, st.DisabledReason = reconcile.Standby, ""
		delete(st.Alerted, "disabled")
	}
	f.setState(st)
	f.archiveWaits.clear(name)
	a := f.worker(name)
	_ = f.db.UpsertAgent(ledger.Agent{Name: name, Host: a.Host, Account: a.Account, Models: a.Models, Container: a.Container, Enabled: true})
	f.event(name, "fleet.enable", "", nil)
}

// Tell relays a message across hosts: a throwaway session in the receiver's
// container delivers it with SendMessage, so it arrives as a peer message.
func (f *Fleet) Tell(ctx context.Context, from, to, text string, now time.Time) error {
	return f.TellKind(ctx, from, to, text, "", now)
}

// TellKind is Tell of a message of a kind (ledger.KindQuestion, KindProgress;
// "" is a report).
func (f *Fleet) TellKind(ctx context.Context, from, to, text, kind string, now time.Time) error {
	if err := asks(from); err != nil {
		return err
	}
	if !ledger.ValidKind(kind) {
		return fmt.Errorf("%w: kind %q: want report, question or progress", ErrBadInput, kind)
	}
	if _, ok := f.cfg.Worker(from); ok {
		if err := f.parkedErr(from, ""); err != nil { // projects.go
			return err
		}
	}
	if _, ok := f.cfg.Worker(from); ok && (kind == "" || kind == ledger.KindReport) {
		said := text
		notes := f.syncBack(ctx, from, f.reportTask(from, now), branchesIn(text, from)...) // syncback.go: the agent's commits reach canonical first
		notes = append(notes, f.baseNotes(ctx, from, said, now)...)                        // fresh.go
		for note := range strings.Lines(withSyncNotes("", notes)) {
			text += own(note)
		}
		note, err := f.checkReport(ctx, from, to, said, true, now) // rules.go: one that lacks what its task owes goes back
		if err != nil {
			return err
		}
		text += own(note)
	}
	return f.deliverMsg(ctx, from, to, text, "", kind, now, true)
}

// inbox reports whether messages to a name are filed on the ledger, for it
// to read, instead of being relayed: a person, or a session that ran a task.
func (f *Fleet) inbox(name string) bool {
	if ledger.IsPerson(name) || name == fleetdAgent { // fleetd's own tasks (reviews) report to the ledger
		return true
	}
	if _, ok := f.cfg.Worker(name); ok || name == f.cfg.Orchestrator.Name {
		return false
	}
	return f.db.IsSession(f.addressee(name)) || f.cfg.Orchestrator.None && f.leads(name)
}

// CanAnswer says a reply can reach a name: an agent, the orchestrator, a person or a session with an inbox.
func (f *Fleet) CanAnswer(name string) bool {
	return name != "" && name == f.cfg.Orchestrator.Name || f.inbox(name) || f.known(name) == nil
}

// noTask files a message under no task, whoever sent it: what fleetd says on
// an agent's behalf (an escalated question) is not the agent's report.
const noTask = "-"

// lateWindow is how long after a task closed its agent's messages still
// belong to it.
const lateWindow = 30 * time.Minute

// reportTask is the task an agent's message is filed under: its current one,
// or else its latest if that closed within lateWindow (a report after done or
// close is still the answer to that task).
func (f *Fleet) reportTask(agent string, now time.Time) string {
	if t := f.State(agent).Task; t != "" {
		return t
	}
	if t, err := f.db.LatestTask(agent); err == nil && t != nil &&
		(t.Closed.IsZero() || now.Sub(t.Closed) < lateWindow) {
		return t.ID
	}
	return ""
}

// Held is a message fleetd could not deliver now and keeps: it goes out when
// its receiver is back, after what was held for it before (resend). It is not
// a failure; the caller is told the message is queued.
type Held struct {
	To    string
	Cause error
	Note  string // what else its sender is told, "" for nothing
}

func (h *Held) Error() string {
	s := fmt.Sprintf("queued: %s cannot take it now (%v); fleetd delivers it when %s is back. Do not send it again.", h.To, h.Cause, h.To)
	if h.Note != "" {
		s += " Note: " + h.Note
	}
	return s
}

func (h *Held) Unwrap() error { return h.Cause }

// tell is Tell with the task an instruction belongs to: a brief, follow-up or
// cancel is filed under its task, like the agent's reports. With no task, an
// agent's own message is filed under its task. A message that does not get
// through is an error: a brief's run is placed again by its caller.
func (f *Fleet) tell(ctx context.Context, from, to, text, task string, now time.Time) error {
	return f.deliverMsg(ctx, from, to, text, task, "", now, false)
}

// send is tell for a message nobody would send again: a follow-up, a cancel
// notice, a message between sessions. When its receiver cannot take it — its
// host does not answer, it is down, or the relay did not get through in
// holdAfter — it is held (*Held) and goes out when the receiver is back.
func (f *Fleet) send(ctx context.Context, from, to, text, task string, now time.Time) error {
	return f.deliverMsg(ctx, from, to, text, task, "", now, true)
}

// unable says why a receiver cannot take a message now, without trying: its
// host does not answer, or its container is down. nil when it may.
func (f *Fleet) unable(to string) error {
	a, ok := f.cfg.Worker(to)
	if !ok {
		return nil
	}
	switch st := f.State(to); {
	case !st.UnreachableSince.IsZero():
		return fmt.Errorf("its host %s does not answer", a.Host)
	case st.Phase == reconcile.Down:
		return fmt.Errorf("its container is down")
	case !st.SignedOut.IsZero():
		return errors.New(fleetapi.SignedOutNote(st.SignedOut))
	}
	if t := f.reopeningOn(to); t != "" {
		return fmt.Errorf("its session of task %s is being brought back", t)
	}
	return nil
}

func (f *Fleet) deliverMsg(ctx context.Context, from, to, text, task, kind string, now time.Time, hold bool) error {
	_, err := f.deliverRelay(ctx, from, to, text, task, kind, 0, now, hold)
	return err
}

// deliverRelay is deliverMsg with what the message replies to, returning its id on the ledger (0 if it is not there).
func (f *Fleet) deliverRelay(ctx context.Context, from, to, text, task, kind string, replyTo int64, now time.Time, hold bool) (int64, error) {
	if !who.OneLine(from) {
		return 0, fmt.Errorf("%w: nobody writes as %q", ErrBadInput, from)
	}
	if f.toNobody(from, to, now) {
		return 0, errNoOrchestrator // noorch.go
	}
	to = f.addressee(to)
	msg := f.seal(text)
	if from != fleetdAgent && from != ledger.Operator {
		if rt := f.reviewing(to); rt != "" {
			return 0, fmt.Errorf("%w: %s is reviewing a merge: only fleetd and the operator reach it until it reports", ErrRefused, to)
		}
	}
	// The receiver is told who sent it and replies there, so the sender must
	// be someone a reply can reach (or a person, who reads the ledger).
	if from != f.cfg.Orchestrator.Name && !f.inbox(from) {
		if err := f.known(from); err != nil {
			return 0, fmt.Errorf("unknown sender: %w", err)
		}
	}
	line := f.Writer(ctx, from, now)
	// What an agent writes while it has a task is filed under that task (done
	// does not clear it: a late report still belongs). Nobody else's does,
	// and neither does a word to another agent that is not the assigner: that
	// is a peer's chat, not a report on the task.
	if _, ok := f.cfg.Worker(from); ok && task == "" {
		task = f.reportTask(from, now)
		if _, toAgent := f.cfg.Worker(to); toAgent && task != "" {
			if t, err := f.db.Task(task); err != nil || t.Assigner != to {
				task = ""
			}
		}
	}
	if task == noTask {
		task = ""
	}
	// A parked session starts no new turn: what comes for it waits for whoever resumes its plan task.
	if p := f.parkedTask(to); p != "" && (task == "" || task == p) {
		if pt, err := f.db.PlanTaskOf(p); err == nil && pt != nil {
			return f.holdForTask(from, pt.Project, pt.ID, cmp.Or(kind, ledger.KindFYI), msg, line, replyTo, now) // threads.go
		}
	}
	// A person's or a session's inbox: stored, read with Inbox and Wait.
	if f.inbox(to) {
		if f.inbox(from) && ledger.IsPerson(from) && ledger.IsPerson(to) {
			return 0, fmt.Errorf("%s does not message %s through the fleet: people read the ledger", from, to)
		}
		mail := f.leadMailOf(ctx, from, to, task, kind, string(msg), now) // leadwake.go; a lead's is delivered once its session has it
		if _, err := f.db.AddRelayMail(ledger.Relay{From: from, To: to, Task: task, Text: string(msg), Kind: kind, At: now, Delivered: mail == nil || !mail.Own, Writer: line, About: aboutOf(ctx)}, mail); err != nil {
			return 0, err
		}
		f.event(from, "fleet.report", "", map[string]any{"to": to, "task": task, "size": len(msg)})
		return 0, nil
	}
	if to != f.cfg.Orchestrator.Name {
		if err := f.known(to); err != nil {
			return 0, err
		}
	}
	// On the ledger before it is sent: a fleetd that dies sending it leaves it
	// there, and the next one sends it again (resend).
	r, peer := f.threadMeta(ledger.Relay{From: from, To: to, Task: task, Text: string(msg), Kind: kind, At: now, ReplyTo: replyTo, Writer: line, About: aboutOf(ctx)}, now) // threads.go
	id, berr := f.db.BeginRelayMail(r, f.leadMailOf(ctx, from, to, task, kind, string(msg), now))
	if berr != nil {
		f.Log("ledger: relay to %s: %v", to, berr)
	} else {
		msg = f.threadStarted(id, r, peer) // threads.go
		if peer {
			f.notePeerAnswer(id, r, now) // projectnotes.go
		}
	}
	var err error
	if hold && berr == nil {
		// In order: what is held for the receiver goes first, and while it
		// cannot go, this waits behind it.
		mu := f.sendLock(to)
		mu.Lock()
		defer mu.Unlock()
		b := f.box(to)
		if err = f.unable(to); err == nil {
			err = f.flush(ctx, to, b, now)
		}
		if err == nil {
			rctx, cancel := context.WithTimeout(ctx, f.holdAfter)
			err = f.relay(rctx, b, to, from, line, msg, task)
			cancel()
		}
		if err != nil && !errors.Is(err, ErrRefused) && !errors.Is(err, errOvertaken) && !lost(err) {
			if errors.Is(err, agent.ErrUnsent) {
				f.logErr("relay to "+to, f.db.CountUnsent(id))
			}
			if e := f.db.HoldRelayWhy(id, err); e != nil {
				f.Log("ledger: hold relay %d: %v", id, e)
				return id, err
			}
			f.event(to, "fleet.relay", "", map[string]any{"from": from, "task": task, "delivered": false, "held": true, "size": len(msg), "error": err.Error()})
			return id, &Held{To: to, Cause: err}
		}
	} else {
		if from != fleetdAgent && from != ledger.Operator {
			mu := f.sendLock(to) // never across a review's fresh session
			mu.Lock()
			defer mu.Unlock()
		}
		err = f.relay(ctx, f.box(to), to, from, line, msg, task)
	}
	if lost(err) {
		f.wentAstray(ctx, from, to, err)
	}
	landed := err == nil
	if landed {
		err = f.takeBack(ctx, from, to, task, f.overtaken(asLanded(ctx), from, to, task), now) // overtaken.go; before anything else is sent to it
	}
	if berr == nil {
		var failed error
		if !landed {
			failed = err
		}
		if e := f.db.EndRelay(id, failed); e != nil {
			f.Log("ledger: end relay %d: %v", id, e)
		}
	}
	f.event(to, "fleet.relay", "", map[string]any{"from": from, "task": task, "delivered": landed, "size": len(msg)})
	if berr != nil {
		id = 0
	}
	return id, err
}

// relay sends a message, and tries again (relayBackoff) when it did not get
// through: a session that is restarting or rotating has nobody to take it for
// a few seconds. Each try of a peer's is refused once the receiver reviews,
// and a lead's or a guest's once the receiver was given other work.
func (f *Fleet) relay(ctx context.Context, b Box, to, from, line string, text sealed, task string) error {
	try := func() error {
		if err := f.overtaken(ctx, from, to, task); err != nil {
			return err
		}
		if from != fleetdAgent && from != ledger.Operator {
			if rt := f.reviewing(to); rt != "" {
				return fmt.Errorf("%w: %s is reviewing a merge: only fleetd and the operator reach it until it reports", ErrRefused, to)
			}
		}
		return hand(ctx, b, to, from, line, text)
	}
	err := try()
	for _, d := range f.relayBackoff {
		if errors.Is(err, ErrRefused) || errors.Is(err, errOvertaken) || errors.Is(err, errNoBox) || errors.Is(err, agent.ErrSignedOut) || lost(err) {
			break
		}
		if err == nil || ctx.Err() != nil {
			break
		}
		if errors.Is(err, agent.ErrUnsent) {
			ctx = agent.AsFile(ctx)
		}
		f.Log("%v; trying again in %s", err, d)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(d):
		}
		err = try()
	}
	f.relayLogin(ctx, to, err, time.Now())
	return err
}

// Inbox is the messages agents and the orchestrator sent the operator,
// after the given id.
func (f *Fleet) Inbox(after int64) ([]ledger.Relay, error) { return f.db.Inbox(after) }

// InboxOf is Inbox of a session's, or a person's: what was sent to them.
func (f *Fleet) InboxOf(to string, after int64) ([]ledger.Relay, error) {
	f.sees(to) // noorch.go
	return f.db.InboxOf(f.addressee(to), after)
}

// WaitResult is why a Wait returned: "message" (the agent wrote to the
// operator), "closed" (its task closed), "phase" (it went down, cooling or
// disabled) or "timeout" (the context ended).
type WaitResult struct {
	Reason  string        `json:"reason"`
	Message *ledger.Relay `json:"message,omitempty"`
	// Written, when there is one, must be told once whether the caller got the message: until then it is nobody's.
	Written func(ok bool) `json:"-"`
	Phase   string        `json:"phase,omitempty"`
	Task    *ledger.Task  `json:"task,omitempty"`
}

// Wait blocks until the agent messages the operator (after the inbox id
// after), its task closes, or it can no longer work, whichever is first.
// With a task named, the agent may be left out (it is the task's), and a
// message is anything filed under the task after the relay id after, whoever
// it was sent to.
func (f *Fleet) Wait(ctx context.Context, agent, task string, after int64) (WaitResult, error) {
	return f.wait(ctx, agent, task, after, "")
}

// WaitNew is Wait for the messages a reader — a session, by name — has not
// been handed yet: it returns the oldest message filed under the task after
// the reader's cursor, and moves the cursor past it. Called again it returns
// the next one, and never the same twice. The task is required.
func (f *Fleet) WaitNew(ctx context.Context, agent, task, reader string) (WaitResult, error) {
	if task == "" || reader == "" {
		return WaitResult{}, fmt.Errorf("%w: wait --new needs a task and a reader", ErrBadInput)
	}
	return f.wait(ctx, agent, task, 0, reader)
}

func (f *Fleet) wait(ctx context.Context, agent, task string, after int64, reader string) (WaitResult, error) {
	if agent == "" && task == "" {
		return WaitResult{}, fmt.Errorf("wait needs an agent or a task")
	}
	if task != "" {
		// A task nobody assigned would never close: say so now, not at the timeout.
		tk, err := f.TaskAgent(task)
		if err != nil {
			return WaitResult{}, err
		}
		if agent == "" {
			agent = tk.Agent
		}
	}
	if err := f.known(agent); err != nil {
		return WaitResult{}, err
	}
	if reader != "" {
		var err error
		if after, err = f.db.Cursor(task, reader); err != nil {
			return WaitResult{}, err
		}
	} else if task != "" && after == 0 {
		// "The answer to my latest instruction": what the agent wrote before
		// the last brief or follow-up answered something older.
		var err error
		if after, err = f.db.LastInstruction(task); err != nil {
			return WaitResult{}, err
		}
	}
	var signed time.Time
	who := f.waiter(task, reader) // noorch.go
	defer func() { f.sees(who) }()
	lead := LeadWaiting(ctx) // leadwake.go
	var met int64            // the message found on its way to the lead's session
	t := time.NewTicker(f.waitEvery)
	defer t.Stop()
look:
	for {
		if time.Since(signed) >= seenEvery {
			f.sees(who)
			signed = time.Now()
		}
		var msgs []ledger.Relay
		var err error
		if task != "" {
			msgs, err = f.db.TaskReports(task, after)
		} else {
			msgs, err = f.db.Inbox(after)
		}
		if err != nil {
			return WaitResult{}, err
		}
		for i := range msgs {
			if task != "" || msgs[i].From == agent {
				if lead != "" {
					if ctx.Err() != nil { // nobody is there to take it
						break
					}
					got, written, err := f.handLead(lead, msgs[i].ID, task, reader, met == msgs[i].ID)
					switch {
					case err != nil:
						return WaitResult{}, err
					case got == ledger.LeadTold:
						after = msgs[i].ID
						continue
					case got == ledger.LeadSending:
						met = msgs[i].ID
						select {
						case <-ctx.Done():
							return WaitResult{Reason: "timeout"}, nil
						case <-t.C:
							continue look
						}
					}
					msgs[i].Delivered = true
					return WaitResult{Reason: "message", Message: &msgs[i], Written: written}, nil
				} else if reader != "" {
					if err := f.db.SetCursor(task, reader, msgs[i].ID); err != nil {
						return WaitResult{}, err
					}
				}
				return WaitResult{Reason: "message", Message: &msgs[i]}, nil
			}
		}
		if len(msgs) > 0 {
			after = msgs[len(msgs)-1].ID
		}
		if task != "" {
			if tk, err := f.db.Task(task); err == nil && !tk.Closed.IsZero() {
				return WaitResult{Reason: "closed", Task: tk}, nil
			}
		}
		st := f.State(agent)
		switch p := st.Phase; p {
		case reconcile.Down, reconcile.CodeMissing, reconcile.Cooling, reconcile.Disabled:
			if !st.Recovering(time.Now()) { // a power cut's start-up fleetd is fixing is no reason to give up
				return WaitResult{Reason: "phase", Phase: string(p)}, nil
			}
		}
		if st.OutOfReach(st.RecordedAt) {
			return WaitResult{Reason: "phase", Phase: string(reconcile.Unreachable)}, nil
		}
		select {
		case <-ctx.Done():
			return WaitResult{Reason: "timeout"}, nil
		case <-t.C:
		}
	}
}

// Restore puts an archived session back on an agent (its own by default):
// the current session is archived first, then the restored one resumed.
func (f *Fleet) Restore(ctx context.Context, id, onto string, now time.Time) error {
	return f.restore(ctx, id, onto, "", now)
}

// restore is Restore leaving the agent on task, which a resume reserved it for ("" for none).
func (f *Fleet) restore(ctx context.Context, id, onto, task string, now time.Time) error {
	m, err := archive.Load(f.archiveRoot(), id)
	if err != nil {
		return err
	}
	name := onto
	if name == "" {
		name = m.Agent
	}
	if err := f.known(name); err != nil {
		return err
	}
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	b := f.box(name)
	st := f.State(name)
	cur := st.SessionID
	if cur == m.SessionID {
		// Its transcript in the container is this archive plus whatever came
		// after; restoring would overwrite that with the older copy.
		return fmt.Errorf("%s is already running session %s; nothing to restore", name, cur)
	}
	if on := f.reopeningOn(name); on != "" && on == task && st.Task != task {
		return fmt.Errorf("%w: %s was given other work meanwhile", ErrConflict, name)
	}
	if st.Phase == reconcile.Working {
		return fmt.Errorf("%s is mid-turn; restore when it is idle", name)
	}
	var curM *archive.Manifest
	if cur != "" {
		curTask := st.Task
		if curTask == task {
			curTask = "" // reserved for the restored session, not the one it replaces
		}
		if curM, err = f.archiveSession(ctx, name, b, st, cur, curTask, reconcile.ReasonRestored, now); err != nil {
			return fmt.Errorf("archiving the current session first: %w", err)
		}
	}
	if _, err := archive.Restore(ctx, b, f.archiveRoot(), id); err != nil {
		return err
	}
	if err := b.Restart(ctx, m.SessionID); err != nil {
		return err
	}
	if curM != nil {
		_ = b.DeleteTranscript(ctx, cur)
	}
	if task == "" || st.Phase == reconcile.Waiting {
		st.Phase = reconcile.Standby
	} // else a look changed it since the worker was reserved (rate-limited, refused): it stays
	st.SessionID, st.Task, st.Done = m.SessionID, task, false
	st.LastBusy, st.NudgedAt, st.CompactedAt = now, time.Time{}, 0
	st.TurnOpen = false           // that turn was the replaced session's
	st.Model, st.ModelID = "", "" // and so was that model
	f.setState(st)
	f.archiveWaits.clear(name)
	f.event(name, "fleet.restore", m.SessionID, map[string]string{"archive": id, "replaced": cur})
	return nil
}

// Row is one worker in the roster: an agent's session slot.
type Row struct {
	Agent string `json:"agent"` // the worker: agent-03, agent-03:2
	// SlotOf is the agent the worker is a slot of, and Slot its number.
	SlotOf      string    `json:"slot_of"`
	Slot        int       `json:"slot"`
	Host        string    `json:"host"`
	Account     string    `json:"account"`
	State       string    `json:"state"`
	Task        string    `json:"task,omitempty"`
	Idle        string    `json:"idle"`
	IdleS       int64     `json:"idle_s"`
	Model       string    `json:"model,omitempty"`
	Alerts      []string  `json:"alerts"`
	RecordedAt  time.Time `json:"recorded_at,omitzero"`
	FiveHour    float64   `json:"five_hour_pct"`
	SevenDay    float64   `json:"seven_day_pct"`
	FiveResets  time.Time `json:"five_hour_resets,omitzero"`
	SevenResets time.Time `json:"seven_day_resets,omitzero"`
	QuotaAt     time.Time `json:"quota_as_of,omitzero"`
	// WeekRoom is the account's weekly room: points a day of its weekly limit
	// left until its 7-day window resets (WeekRoom).
	WeekRoom float64   `json:"week_room_per_day"`
	Context  float64   `json:"context_pct"`
	Low      bool      `json:"low,omitempty"`
	Reserved bool      `json:"reserved,omitempty"`
	Models   []string  `json:"models"`
	Session  string    `json:"session,omitempty"`
	Reason   string    `json:"disabled_reason,omitempty"`
	Cooling  time.Time `json:"cooling_until,omitzero"`
	// SignedOut is since when its account's login does not work (signedout.go).
	SignedOut time.Time `json:"signed_out,omitzero"`
	// SetAside is since when no task goes to it because one could not start there for its login (setAside).
	SetAside time.Time `json:"set_aside,omitzero"`
	// Unreachable: its host did not answer the last tick.
	Unreachable bool `json:"unreachable,omitempty"`
	// Rotating: its task is done, and its fresh session is not up yet.
	Rotating bool `json:"rotating,omitempty"`
	// Waits is why it is idle with a task open (state waiting).
	Waits *fleetapi.Waits `json:"waits,omitempty"`
}

// activeAlerts is the alerts fired and not yet cleared: reconcile keeps a
// key in Alerted for exactly as long as its episode lasts.
func activeAlerts(st reconcile.State) []string {
	out := []string{}
	for k, on := range st.Alerted {
		if on {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Status is the roster, one row per worker, in agent and slot order.
func (f *Fleet) Status(now time.Time) []Row {
	var rows []Row
	for _, a := range f.cfg.Workers() {
		name := a.Name
		st := f.State(name)
		idle, idleS := "", int64(0)
		if !st.LastBusy.IsZero() && st.Phase != reconcile.Working {
			idle, idleS = Dur(now.Sub(st.LastBusy)), int64(now.Sub(st.LastBusy).Seconds())
		}
		phase, task := st.Phase, st.Task
		if st.Done { // closed: the archive and fresh session wait for the idle tick, the task does not
			task = ""
			if phase == reconcile.Waiting {
				phase = reconcile.Standby
			}
		}
		if task != "" && phase == reconcile.Standby {
			phase = reconcile.Waiting // assigned since the last tick
		}
		var waits *fleetapi.Waits
		if phase == reconcile.Waiting && st.UnreachableSince.IsZero() {
			waits = f.waits(f.standingOf(name, st, now))
		}
		if st.OutOfReach(now) {
			phase = reconcile.Unreachable // shown, not stored: the phase is kept for its return
		}
		// As of now, as the account's own row is: a window that has reset since
		// the tick shows reset, and no longer low or reserved.
		q := st.Quota.Aged(now)
		low := st.Low && q.FiveHourResets.Equal(st.Quota.FiveHourResets)
		reserved := st.Reserved && q.SevenDayResets.Equal(st.Quota.SevenDayResets)
		rows = append(rows, Row{Agent: name, SlotOf: a.Agent, Slot: a.Slot, Host: a.Host, Account: a.Account, State: string(phase), Task: task,
			Idle: idle, IdleS: idleS, Model: st.Model, Alerts: activeAlerts(st), RecordedAt: st.RecordedAt, FiveHour: q.FiveHour, SevenDay: q.SevenDay, FiveResets: q.FiveHourResets,
			SevenResets: q.SevenDayResets, QuotaAt: q.At, WeekRoom: WeekRoom(q.SevenDay, q.SevenDayResets, now), Context: st.ContextPct, Low: low,
			Reserved: reserved, Models: a.Models, Session: st.SessionID, Reason: st.DisabledReason, Cooling: st.CoolingUntil, SignedOut: st.SignedOut, SetAside: st.DeadLogin.Aside,
			Unreachable: !st.UnreachableSince.IsZero(), Rotating: st.Done, Waits: waits})
	}
	return rows
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// Dur is a short human duration: 45s, 10m, 3h20m, 2d4h.
func Dur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		h := int(d.Hours())
		if m := int(d.Minutes()) % 60; m != 0 {
			return fmt.Sprintf("%dh%dm", h, m)
		}
		return fmt.Sprintf("%dh", h)
	default:
		days := int(d.Hours()) / 24
		return fmt.Sprintf("%dd%dh", days, int(d.Hours())%24)
	}
}

// DB exposes the ledger for read-only queries.
func (f *Fleet) DB() *ledger.DB { return f.db }

// Config is the fleet's configuration.
func (f *Fleet) Config() *config.Config { return f.cfg }

// ArchiveRoot is where archives live.
func (f *Fleet) ArchiveRoot() string { return f.archiveRoot() }

// resumeNote is what fleetd adds to the carry-on prompt of a session that
// was restarted on a task: what the task is, what is waiting to be delivered
// to it, and what its worktrees look like — from what fleetd already has.
// Each piece that cannot be had is left out.
func (f *Fleet) resumeNote(ctx context.Context, name string, b Box, task string) string {
	var sb strings.Builder
	if th, err := f.db.TaskThread(task); err == nil {
		for _, m := range th {
			if m.From == name {
				continue
			}
			lines := strings.Split(strings.TrimSpace(m.Text), "\n")
			sb.WriteString("\n\nTask " + task + " began with:\n> " + clip(strings.Join(lines[:min(len(lines), 3)], "\n> "), 400))
			break
		}
	}
	if pend, err := f.db.Pending(name, time.Time{}); err == nil && len(pend) > 0 {
		sb.WriteString(fmt.Sprintf("\n\n%d message(s) arrived while you were down and come next, oldest first:", len(pend)))
		for _, r := range pend[:min(len(pend), 5)] {
			sb.WriteString(fmt.Sprintf("\n- from %s: %s", r.From, who.Quote(clip(strings.SplitN(strings.TrimSpace(r.Text), "\n", 2)[0], 80))))
		}
	}
	if wts, err := b.Worktrees(ctx); err == nil && slices.ContainsFunc(wts, func(w agent.Worktree) bool { return w.UsedBySlot == 0 }) {
		sb.WriteString("\n\nYour worktrees now:")
		for _, w := range wts {
			if w.UsedBySlot != 0 {
				continue // a sibling slot's work in progress, not this session's
			}
			sb.WriteString(fmt.Sprintf("\n- %s on %s: ", w.Path, firstNonEmpty(w.Branch, "(unknown branch)")))
			switch {
			case w.Dirty < 0:
				sb.WriteString("git could not read it")
			case w.Dirty == 0:
				sb.WriteString("clean")
			default:
				sb.WriteString(fmt.Sprintf("%d changed (git status --short: %s)", w.Dirty, strings.ReplaceAll(strings.TrimSpace(w.Status), "\n", "; ")))
			}
			if w.Unpushed > 0 {
				sb.WriteString(fmt.Sprintf(", %d commit(s) not pushed", w.Unpushed))
			}
		}
	}
	sb.WriteString("\n\nBackground commands you started were killed with the old session: run again any you still need.")
	return sb.String()
}
