// Package reconcile decides what to do about one agent, once per tick.
//
// Decide is pure: it is handed the agent's remembered State and what was just
// observed, and returns the new State and the actions to take. fleetd runs
// the actions. Keeping the decision free of I/O is what lets every row of the
// lifecycle table (docs/AGENT-FLEET.md) be tested without a container.
package reconcile

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

// Phase is where an agent is in its lifecycle.
type Phase string

const (
	Standby  Phase = "standby"  // idle, no task: ready for work
	Working  Phase = "working"  // a turn in flight
	Waiting  Phase = "waiting"  // idle with a task open
	Cooling  Phase = "cooling"  // rate-limited until its window resets
	Disabled Phase = "disabled" // its subscription refused it; needs you
	Down     Phase = "down"     // its container is not running
	// CodeMissing: agent-run found the shared code directory empty and exits
	// so Docker restarts the container onto the real mount.
	CodeMissing Phase = "code_missing"
	// Unreachable is shown, never stored: fleetd has not been able to ask the
	// agent's host about it for unreachableAfter (State.OutOfReach). Its
	// phase is kept as it was, for when the host is back.
	Unreachable Phase = "unreachable"
)

// State is what fleetd remembers about one agent between ticks.
type State struct {
	Name      string `json:"name"`
	Phase     Phase  `json:"phase"`
	SessionID string `json:"session_id"`
	Task      string `json:"task,omitempty"`
	// Done is set by `fleetctl done`, at DoneAt; the next idle tick rotates.
	Done   bool      `json:"done,omitempty"`
	DoneAt time.Time `json:"done_at,omitzero"`
	// ReportNudged: the agent, silent on its task with a word owed, was asked
	// to report; cleared once it writes back.
	ReportNudged bool `json:"report_nudged,omitempty"`
	// HookIdle: the session's hooks say its last turn ended (Stop) and no
	// tool has run since. Claude Code calls a session busy while a background
	// command it started runs, turn or no turn; the hooks tell the two apart.
	HookIdle bool `json:"hook_idle,omitempty"`

	LastBusy     time.Time   `json:"last_busy"`
	Restarts     []time.Time `json:"restarts,omitempty"`
	NudgedAt     time.Time   `json:"nudged_at,omitempty"`
	CompactedAt  int64       `json:"compacted_at,omitempty"` // transcript size when /compact was typed
	CoolingUntil time.Time   `json:"cooling_until,omitempty"`
	// WaitingSince is when the session started waiting on something only a
	// person at its terminal can answer (a dialog).
	WaitingSince time.Time `json:"waiting_since,omitzero"`
	// DialogSince is when a session without a task was first seen on a dialog
	// fleetd does not get past, with nobody at its pane.
	DialogSince time.Time `json:"dialog_since,omitzero"`
	// PaneOrphanSince is when the pane was first seen alive with no session
	// registered for it: starting, or wedged.
	PaneOrphanSince time.Time `json:"pane_orphan_since,omitzero"`
	DisabledReason  string    `json:"disabled_reason,omitempty"`
	// SignedOut is since when its account's login does not work; fleetd sets it (daemon/signedout.go).
	SignedOut time.Time `json:"signed_out,omitzero"`
	DeadLogin DeadLogin `json:"dead_login,omitzero"`
	// APIError is the temporary API error that ended the session's last turn, and APIErrorAt when: its StopFailure
	// hook wakes it. Alerted shows it ("api_error") until a turn gets somewhere.
	APIError   string    `json:"api_error,omitempty"`
	APIErrorAt time.Time `json:"api_error_at,omitzero"`
	// CarriedOn: the session went on by itself since it was rate-limited.
	CarriedOn bool `json:"carried_on,omitempty"`
	// Untyped are prompts a dialog in the pane kept from being typed into session UntypedFor, oldest first.
	Untyped    []string `json:"untyped,omitempty"`
	UntypedFor string   `json:"untyped_for,omitempty"`

	// Proc is the claude process last seen running the agent's session
	// (Obs.Proc). TurnOpen: that session began a turn (UserPromptSubmit, or
	// seen busy) and no Stop has ended it; TurnProc is the process the turn
	// ran in. When the session is next seen idle in another process, the
	// turn died with the old one — a power cut, a crash, a container restart
	// — and fleetd tells the session to carry on with its task.
	Proc     string `json:"proc,omitempty"`
	TurnOpen bool   `json:"turn_open,omitempty"`
	TurnProc string `json:"turn_proc,omitempty"`
	// Prompted is the session that was given a prompt and has not ended its
	// turn, by its hooks alone: a dialog can make a session look busy.
	Prompted string `json:"prompted,omitempty"`
	// StartTried is when fleetd last started the container Docker had left
	// stopped, and StartFailing since when it has been failing to start.
	StartTried   time.Time `json:"start_tried,omitzero"`
	StartFailing time.Time `json:"start_failing,omitzero"`
	// CodeMissingSince is when the agent was first seen without its code
	// share, in the current episode.
	CodeMissingSince time.Time `json:"code_missing_since,omitzero"`
	// UnreachableSince is when fleetd first failed to ask the agent's host
	// about its container, in the current episode.
	UnreachableSince time.Time `json:"unreachable_since,omitzero"`

	// AwaySince is when fleetd first found the agent's host out of reach or
	// its container not running, in the current episode. Time away is not
	// idleness: IdleAway is what has gone by, away, since the idle clock
	// started at IdleBase (trackAway).
	AwaySince time.Time     `json:"away_since,omitzero"`
	IdleAway  time.Duration `json:"idle_away,omitempty"`
	IdleBase  time.Time     `json:"idle_base,omitzero"`
	// HostBackAt is when the agent was last seen again after its host or
	// container was away, or on a host with another boot id. For a while
	// after it, a session that will not start is a host still coming up, not
	// a crashing session (HostSettle).
	HostBackAt time.Time `json:"host_back_at,omitzero"`
	// BootID is the host's boot id as last seen with a session up.
	BootID string `json:"boot_id,omitempty"`

	// Low and Reserved are quota flags, independent of the phase: a low agent
	// still works, but new tasks should prefer others.
	Low      bool  `json:"low,omitempty"`
	Reserved bool  `json:"reserved,omitempty"`
	Quota    Quota `json:"quota"`
	// Line is what the session's own status line says, where Quota is the
	// account's newest measurement, whoever made it.
	Line Line `json:"line,omitzero"`
	// QuotaHeld: fleetd's orchestrator knows the agent as held back by its
	// quota (cooling, low or reserved), and has not been told it is free yet.
	// Kept on the agent's slot 1, which speaks for its slots.
	QuotaHeld bool `json:"quota_held,omitempty"`

	// Model is the last status line's model, and RecordedAt the tick that
	// wrote this state: the console shows both next to what it saw live.
	Model      string    `json:"model,omitempty"`
	RecordedAt time.Time `json:"recorded_at,omitzero"`
	// ModelID is the model's id as the status line gave it (Model is its
	// display name), for telling whether a session runs the model wanted.
	ModelID string `json:"model_id,omitempty"`
	// ModelAsked is the model fleetd last typed /model for, ModelAskedKey the
	// session and process it was typed into, and ModelAskedAt when: one ask
	// per change, and a fresh session or process is asked again.
	ModelAsked    string    `json:"model_asked,omitempty"`
	ModelAskedKey string    `json:"model_asked_key,omitempty"`
	ModelAskedAt  time.Time `json:"model_asked_at,omitzero"`
	// ModelAsks counts the asks for that model; ModelTook says the screen
	// showed the last one take, before the status line did.
	ModelAsks int  `json:"model_asks,omitempty"`
	ModelTook bool `json:"model_took,omitempty"`
	// ModelHand is the id of the model a person picked at the pane of session
	// ModelHandSession while ModelHandWant was wanted; it stays until the
	// next task. AttachedAt is when a person was last seen at the pane.
	ModelHand        string    `json:"model_hand,omitempty"`
	ModelHandSession string    `json:"model_hand_session,omitempty"`
	ModelHandWant    string    `json:"model_hand_want,omitempty"`
	AttachedAt       time.Time `json:"attached_at,omitzero"`
	// Taken is why no /model may be typed into the pane, as last seen.
	// DraftSince is when the draft in its input box was first seen, and
	// DraftTold that you were told of it.
	Taken      string    `json:"taken,omitempty"`
	DraftSince time.Time `json:"draft_since,omitzero"`
	DraftTold  bool      `json:"draft_told,omitempty"`

	ContextPct float64 `json:"context_pct,omitempty"`
	CostUSD    float64 `json:"cost_usd,omitempty"`
	// Alerted keys alerts already sent, so each fires once per episode.
	Alerted map[string]bool `json:"alerted,omitempty"`
}

// OutOfReach reports whether the agent's host has been out of fleetd's reach
// for unreachableAfter: it shows as unreachable, and takes no new work.
func (s State) OutOfReach(now time.Time) bool {
	return !s.UnreachableSince.IsZero() && now.Sub(s.UnreachableSince) >= unreachableAfter
}

// Recovering reports whether the agent is out of work only while fleetd
// brings it back: its container failed to start and fleetd is starting it,
// or it came up before its code share (a boot's race). Neither has gone on
// long enough to be news.
func (s State) Recovering(now time.Time) bool {
	switch s.Phase {
	case Down:
		return !s.StartFailing.IsZero() && now.Sub(s.StartFailing) < startAlertAfter
	case CodeMissing:
		return !s.CodeMissingSince.IsZero() && now.Sub(s.CodeMissingSince) < codeMissingAfter
	}
	return false
}

// Quota is the account's last known windows. It is the account's truth, so
// it is kept across sessions and aged out only at its reset.
type Quota struct {
	FiveHour       float64   `json:"five_hour"`
	FiveHourResets time.Time `json:"five_hour_resets"`
	SevenDay       float64   `json:"seven_day"`
	SevenDayResets time.Time `json:"seven_day_resets"`
	// At is when the newer of the two windows was measured.
	At time.Time `json:"at"`
	// FiveHourAt and SevenDayAt are when each window was measured: a live
	// reading's own time, a status line's last turn. Zero is not known, which
	// is older than any time.
	FiveHourAt time.Time `json:"five_hour_at,omitzero"`
	SevenDayAt time.Time `json:"seven_day_at,omitzero"`
	// FiveHourSource and SevenDaySource say what measured each window, in the
	// ledger's words.
	FiveHourSource string `json:"five_hour_source,omitempty"`
	SevenDaySource string `json:"seven_day_source,omitempty"`
}

// What measures a window.
const (
	SourceProbe      = "probe"
	SourceStatusline = "statusline"
)

// Line is a session's status line as last seen. It shows the windows as of
// the session's last turn for as long as the session lives, so Quota is dated
// by the look that first found it changed, not by the last look.
type Line struct {
	Session string    `json:"session,omitempty"`
	CostUSD float64   `json:"cost_usd,omitempty"`
	Seen    time.Time `json:"seen,omitzero"` // the last look that found windows in it
	Quota   Quota     `json:"quota,omitzero"`
}

// Newest is, window by window, the newer measurement of q and o, whether it
// is the higher or not: use goes down within a window when a plan's limit is
// raised or the provider resets it. Of two made at one time a live reading
// stands, since a status line is dated by the tick that saw it; else the later
// reset does, then the higher use.
func (q Quota) Newest(o Quota) Quota {
	if newerWindow(q.FiveHourAt, o.FiveHourAt, q.FiveHourSource, o.FiveHourSource, q.FiveHourResets, o.FiveHourResets, q.FiveHour, o.FiveHour) {
		q.FiveHour, q.FiveHourResets, q.FiveHourAt, q.FiveHourSource = o.FiveHour, o.FiveHourResets, o.FiveHourAt, o.FiveHourSource
	}
	if newerWindow(q.SevenDayAt, o.SevenDayAt, q.SevenDaySource, o.SevenDaySource, q.SevenDayResets, o.SevenDayResets, q.SevenDay, o.SevenDay) {
		q.SevenDay, q.SevenDayResets, q.SevenDayAt, q.SevenDaySource = o.SevenDay, o.SevenDayResets, o.SevenDayAt, o.SevenDaySource
	}
	return q.dated(o.At)
}

func newerWindow(qAt, oAt time.Time, qSrc, oSrc string, qResets, oResets time.Time, qUsed, oUsed float64) bool {
	switch {
	case !oAt.Equal(qAt):
		return oAt.After(qAt)
	case !qAt.IsZero() && (oSrc == SourceProbe) != (qSrc == SourceProbe):
		return oSrc == SourceProbe
	case !oResets.Equal(qResets):
		return oResets.After(qResets)
	}
	return oUsed > qUsed
}

// ClockSlack is how far after a tick's own time a measurement may be dated: a
// tick keeps the time it began at, and a live reading or a refresh may end
// while it runs.
const ClockSlack = 2 * time.Minute

// Known is q as it may be believed at now: a window dated later was measured
// while the clock was wrong, so when is not known, and any dated measurement
// stands over it.
func (q Quota) Known(now time.Time) Quota {
	end := now.Add(ClockSlack)
	if q.FiveHourAt.After(end) {
		q.FiveHourAt = time.Time{}
	}
	if q.SevenDayAt.After(end) {
		q.SevenDayAt = time.Time{}
	}
	if q.At.After(end) {
		q.At = time.Time{}
		q = q.dated(time.Time{})
	}
	return q
}

// dated sets At from the windows' own times; from the later of At and at when
// neither is known.
func (q Quota) dated(at time.Time) Quota {
	if q.FiveHourAt.IsZero() && q.SevenDayAt.IsZero() {
		if at.After(q.At) {
			q.At = at
		}
		return q
	}
	q.At = q.FiveHourAt
	if q.SevenDayAt.After(q.At) {
		q.At = q.SevenDayAt
	}
	return q
}

// Source is what measured the newer of the two windows.
func (q Quota) Source() string {
	if q.SevenDayAt.After(q.FiveHourAt) || q.FiveHourSource == "" {
		return q.SevenDaySource
	}
	return q.FiveHourSource
}

// Aged is q as of now: a window whose reset has passed is a new one that no
// turn has reported yet, so it is reset, not kept with the use it had.
func (q Quota) Aged(now time.Time) Quota {
	if !q.FiveHourResets.IsZero() && !now.Before(q.FiveHourResets) {
		q.FiveHour, q.FiveHourResets = 0, time.Time{}
	}
	if !q.SevenDayResets.IsZero() && !now.Before(q.SevenDayResets) {
		q.SevenDay, q.SevenDayResets = 0, time.Time{}
	}
	return q
}

// CPUCounter is a container's CPU counter as one look found it.
type CPUCounter struct {
	Usage  time.Duration // CPU time used since the container started
	Uptime time.Duration // the host's uptime at the reading
	Cores  float64       // what it may use at once; 0 is no limit
}

// Obs is one tick's observation of an agent.
type Obs struct {
	Now         time.Time
	CPU         *CPUCounter // nil when it could not be read
	ContainerUp bool
	// ContainerFailed is Docker's error when the container is stopped because
	// Docker could not start it, which its restart policy never retries.
	ContainerFailed string
	PaneAlive       bool
	// PanePID is the pid of the claude the pane runs, when known; it tells the
	// agent's own session from a stray using the same name.
	PanePID int
	// Proc names the claude process the pane runs: the host's boot id and
	// the pane's pid, so a process after a reboot is never taken for the one
	// before it.
	Proc string
	// Screen is the pane's visible text (its last lines), for dialogs that
	// block a session before it has registered one.
	Screen string
	// Attached: a client that can type is attached to the pane and was used
	// lately, so a person may be at it. Draft: text stands in its input box.
	// Taken says which of them holds back a /model, "" for neither.
	Attached, Draft bool
	Taken           string
	// StaleVoice: the pane's session was started in another voice than
	// fleet.yaml now gives the agent.
	StaleVoice bool
	// CurrentSession is the session agent-run last started (/work/.fleet/current).
	CurrentSession  string
	Sessions        []observe.Agent // interactive sessions in the container
	Status          *observe.Status // latest status-line snapshot
	Events          []observe.Event // hook events since the last tick
	TranscriptSize  int64
	TranscriptMTime time.Time
	// Owes: the agent owes its open task the next word (the ledger's last
	// message on the task was to it), so it was still working on it.
	Owes bool
	// Asking: the agent has a question out under its task (without a task: any
	// question to or from it, lately) that nobody has
	// answered (it is blocked in fleetctl ask, or waits for an answer): it is
	// not idle, only waiting on someone else, and is not nudged to report or
	// archived for it. AnsweredAt is when its latest question was answered:
	// the idle clock counts from then.
	Asking     bool
	AnsweredAt time.Time
	// Unreachable is the agent's host when it could not be asked about the
	// container: nothing else in the observation is known. (Why is in
	// fleetd's fleet.unreachable event.)
	Unreachable string
	// Outbox is what fleetctl tell queued in the container while fleetd did
	// not answer, oldest first. fleetd delivers it; it decides nothing.
	Outbox []Outboxed
	// Sibling: the worker is an agent's slot 2 or later. The container is
	// slot 1's to start and to report on: a sibling only follows it.
	Sibling bool
}

// Outboxed is one message an agent queued for fleetd (fleetctl tell).
type Outboxed struct {
	File string    `json:"-"`
	From string    `json:"from"`
	To   string    `json:"to"`
	Text string    `json:"text"`
	Kind string    `json:"kind,omitempty"`
	At   time.Time `json:"at"`
}

// Kind is what an action does.
type Kind string

const (
	Start        Kind = "start"         // start the container Docker left stopped
	Restart      Kind = "restart"       // restart the pane on Session (resume)
	Rotate       Kind = "rotate"        // archive Session, start a fresh one
	ArchiveStray Kind = "archive_stray" // archive and stop a session that is not the agent's
	Compact      Kind = "compact"       // type /compact into the pane
	Prompt       Kind = "prompt"        // type Text into the pane
	Push         Kind = "push"          // tell the orchestrator (webhook)
	Alert        Kind = "alert"         // tell you (phone)
)

// paneGrace is how long a live pane may run without a registered session
// before it is treated as wedged and restarted.
const paneGrace = 2 * time.Minute

// dialogs are the screens Claude Code stops on until a person answers, by a
// line that is on screen only while they are open.
var dialogs = []struct{ marker, name string }{
	{"By proceeding, you accept all responsibility for actions taken while running in Bypass Permissions mode", "the Bypass Permissions warning"},
}

// Dialog names the blocking dialog a pane's text shows, or "".
func Dialog(screen string) string {
	flat := strings.Join(strings.Fields(screen), " ") // a narrow pane wraps lines
	for _, d := range dialogs {
		if strings.Contains(flat, d.marker) {
			return d.name
		}
	}
	return ""
}

// SwitchDialog is Blocking's name for the dialog a /model opens, the one fleetd answers itself.
const SwitchDialog = "the model switch dialog"

// otherDialog is Blocking's name for a dialog fleetd has no name for.
const otherDialog = "a dialog"

// dialogWait is how long a session without a task may show a dialog fleetd does not get past before a fresh one takes
// its place.
const dialogWait = 2 * time.Minute

// leftWait is how long after a person left its pane a session at a dialog is still theirs.
const leftWait = 10 * time.Minute

// pickedOption is a dialog's selected numbered option.
var pickedOption = regexp.MustCompile(`^❯ \d+\. `)

// carriesOn is a usage limit's banner: Claude Code goes on by itself, and its Esc only calls that off.
var carriesOn = regexp.MustCompile(`^Continuing (automatically|shortly)\b[^·]* · esc to cancel$`)

// withoutBanner is a screen's lines but carriesOn, which a narrow pane wraps.
func withoutBanner(lines []string) (kept []string, had bool) {
next:
	for i := 0; i < len(lines); i++ {
		for n := 1; n <= 3 && i+n <= len(lines); n++ {
			if carriesOn.MatchString(strings.Join(strings.Fields(strings.Join(lines[i:i+n], " ")), " ")) {
				i, had = i+n-1, true
				continue next
			}
		}
		kept = append(kept, lines[i])
	}
	return kept, had
}

// screenLines is a screen's lines that say something.
func screenLines(screen string) (lines []string) {
	for _, l := range strings.Split(screen, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// Blocking names what waits for a person's key at the foot of a pane's screen (a permission prompt, a question, any
// dialog), or "". Text typed there answers it: a "continue" and Enter approves a removal.
func Blocking(screen string) string {
	lines, _ := withoutBanner(screenLines(screen))
	rule := func(i int) bool { return i < len(lines) && strings.HasPrefix(lines[i], "──") }
	picked, box := -1, -1
	for i, l := range lines {
		if pickedOption.MatchString(l) {
			picked = i
		}
		if rule(i) && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "❯") {
			for j := i + 2; j < len(lines); j++ {
				if rule(j) {
					box = j // the input box ends here: the session takes a prompt
					break
				}
			}
		}
	}
	foot := strings.ToLower(strings.Join(strings.Fields(strings.Join(lines[max(0, len(lines)-3):], " ")), " "))
	known := Dialog(screen)
	if !strings.Contains(foot, "esc to cancel") && (box > picked || picked < 0 && (box >= 0 || known == "")) {
		return ""
	}
	flat := strings.Join(strings.Fields(strings.Join(lines[box+1:], " ")), " ")
	switch {
	case strings.Contains(flat, "Do you want to "), strings.Contains(flat, "Would you like to proceed?"):
		return "a permission prompt"
	case slices.Contains(lines, "Switch model?"):
		return SwitchDialog
	case known != "":
		return known
	case strings.Contains(foot, "enter to select"):
		return "a question"
	}
	return otherDialog
}

// turnEvents are the hooks of a turn that gets somewhere.
var turnEvents = []string{"UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop"}

// carryOnWait is how long past a usage limit's reset Claude Code has to go on by itself.
const carryOnWait = 5 * time.Minute

// stuckAfter is how long a session may wait on a dialog before you are told.
const stuckAfter = 5 * time.Minute

// startEvery is how often fleetd starts a container Docker failed to start,
// and startAlertAfter how long that may go on before you are told.
const (
	startEvery      = time.Minute
	startAlertAfter = 10 * time.Minute
)

// dockerCause is what runc found wrong in Docker's start error, without the
// layers ("failed to create shim task: OCI runtime create failed: …") that
// passed it up.
func dockerCause(err string) string {
	if _, cause, ok := strings.Cut(err, "error during container init: "); ok {
		return cause
	}
	return err
}

// reportNudge is how long an agent may sit idle, its turn over, owing its task
// a word, before it is asked to report: its report failed to send (fleetd was
// away), or it stopped without one.
const reportNudge = 10 * time.Minute

// reportText is what such an agent is asked.
func reportText(task string) string {
	return fmt.Sprintf("Task %s: whoever gave it to you has heard nothing from you since their last message. "+
		"If you have finished, send your report now — and if a report failed to send earlier, send it again. "+
		"If you are blocked, or waiting on something, report that instead. Do not start the task over.", task)
}

// doneGrace is how long a session may stay busy after its task is done
// before it is rotated anyway: the task is closed, and the agent is out of the
// pool until it has its fresh session.
const doneGrace = 3 * time.Minute

// codeMissingAfter is how long an agent may go without its code share before
// you are told: at boot it is a race, over within a restart or two.
const codeMissingAfter = 3 * time.Minute

// unreachableAfter is how long an agent's host may be out of fleetd's reach
// before the agent shows as unreachable and you are told: a boot, a network
// blip, a Docker restart pass well within it.
const unreachableAfter = 5 * time.Minute

// turnSettle is how long a session may sit idle, in the process that ran
// it, on a turn no Stop ended before the turn is taken as over: a person
// pressed Escape (Claude Code runs no Stop hook for that).
const turnSettle = 2 * time.Minute

// resumeText is what a session whose turn was cut short is told.
func resumeText(task string) string {
	return fmt.Sprintf("Your session was restarted while you were working on task %s "+
		"(a power cut, a crash or a container restart). Whatever it was running was killed: "+
		"the turn you were in, and any background command you were waiting on. Check where "+
		"things stand first: git status in your worktree, and what your last steps left behind. "+
		"Then carry on with the task from there. Do not start it over. Run anything long as a "+
		"background command of your session, so you are woken when it ends — never detached with "+
		"nohup, setsid or &.", task)
}

// PromptResume is the Reason of the Prompt that tells a restarted session to
// carry on: fleetd adds what it knows (resumeNote) to its Text.
const PromptResume = "resume"

// DeadLogin is what fleetd knows of an account whose login was refused. The
// quota probe and the containers may log in with different tokens, so what is
// known of each is kept apart.
type DeadLogin struct {
	// Probe and Session are since when the account is held because the quota
	// probe's login was refused, and because one of its containers' was.
	Probe   time.Time `json:"probe,omitzero"`
	Session time.Time `json:"session,omitzero"`
	// Gone is since when the account's agent has no login at all: a person's token that it had was taken away. No
	// answer of its container ends that, for a turn on the old login still works.
	Gone time.Time `json:"gone,omitzero"`
	// Began is when the refusals that led to the hold began.
	Began time.Time `json:"began,omitzero"`
	// ProbeTold and SessionTold outlive the hold: you were told, and that login has not worked since.
	ProbeTold   bool `json:"probe_told,omitempty"`
	SessionTold bool `json:"session_told,omitempty"`
	// Owed says that you count as told that it is signed out, but the notice has not gone out yet.
	Owed bool `json:"owed,omitempty"`
	// Aside is since when the account's workers are passed over because a task could not start on one for its login:
	// before the login counts as dead, and until it works. AsideTold is as ProbeTold; AsideBack says you are still to be
	// told that it works again. Of both you are told outside the quiet hours only.
	Aside     time.Time `json:"aside,omitzero"`
	AsideTold bool      `json:"aside_told,omitempty"`
	AsideBack bool      `json:"aside_back,omitempty"`
	// On is the worker whose container's login was refused, Refused when, and
	// Print tells that login from the next one (a hash).
	On      string    `json:"on,omitempty"`
	Refused time.Time `json:"refused,omitzero"`
	Print   string    `json:"print,omitempty"`
}

// Since is since when the account is held, or zero.
func (d DeadLogin) Since() time.Time {
	since := d.Probe
	for _, t := range []time.Time{d.Session, d.Gone} {
		if since.IsZero() || !t.IsZero() && t.Before(since) {
			since = t
		}
	}
	return since
}

// Told says you know of a login that has not worked since.
func (d DeadLogin) Told() bool { return d.ProbeTold || d.SessionTold || d.AsideTold }

// ReasonAuth is the StopFailure of a session whose login was refused, and the
// DisabledReason an older fleetd gave for it.
const ReasonAuth = "authentication_failed"

// Reasons a session ends.
const (
	ReasonTaskDone = "task_done"
	ReasonStale    = "stale"
	ReasonCrashed  = "crashed"
	ReasonStray    = "stray"
	ReasonRestored = "restored"
	ReasonDialog   = "dialog" // no task, and a dialog on its screen that fleetd does not get past
	ReasonVoice    = "voice"  // a standby session in the voice before the one in fleet.yaml
)

// Action is one thing for fleetd to do.
type Action struct {
	Kind    Kind
	Session string
	PID     int
	Task    string
	Reason  string
	Event   string // Push: fleet.agent.<…>
	Text    string
}

func (a Action) String() string {
	return fmt.Sprintf("%s(%s %s %s)", a.Kind, a.Session, a.Reason, a.Event)
}

// Decide is one tick for one agent.
func Decide(th config.Thresholds, st State, o Obs) (State, []Action) {
	var acts []Action
	if st.Alerted == nil {
		st.Alerted = map[string]bool{}
	}
	push := func(event, text string) {
		acts = append(acts, Action{Kind: Push, Event: "fleet.agent." + event, Text: text})
	}
	alertOnce := func(key, text string) {
		if !st.Alerted[key] {
			st.Alerted[key] = true
			acts = append(acts, Action{Kind: Alert, Text: text})
		}
	}

	// A host back from out of reach has most likely rebooted, and its
	// containers race its code share anew: how long one has failed to start,
	// or run without its code, counts from now, not from before the outage.
	if o.Unreachable == "" && st.OutOfReach(o.Now) {
		st.StartTried, st.StartFailing, st.CodeMissingSince = time.Time{}, time.Time{}, time.Time{}
	}

	st = trackAway(st, o)
	st = observeQuota(th, st, o)
	if st.Reserved {
		alertOnce("reserved", fmt.Sprintf("%s: 7-day window at %.0f%% — small tasks only until it resets", st.Name, st.Quota.SevenDay))
	} else {
		delete(st.Alerted, "reserved")
	}

	// agent-run holds off starting claude while HOME is unwritable (an image
	// built with another home than fleet.yaml's); it logs this on each retry.
	for _, e := range o.Events {
		if e.Event == "agent-run.home_unwritable" && !st.Alerted["home"] {
			push("home_unwritable", st.Name+": HOME is not writable in its container")
			alertOnce("home", fmt.Sprintf("%s: HOME is not writable in its container, so it cannot start — the image's home does not match fleet.yaml; rebuild with fleetctl image build", st.Name))
		}
	}

	// agent-run exits, rather than start claude, when the shared code
	// directory is empty (a bind of the NFS automount stub before the share
	// was mounted); Docker's restart policy re-binds it. Until a session is
	// up again the agent shows as code_missing, not waiting or down.
	// At boot that is a race agent-run usually wins on its next restart, so it
	// is news only once it has gone on for codeMissingAfter.
	for _, e := range o.Events {
		if e.Event == "agent-run.code_missing" {
			if st.CodeMissingSince.IsZero() {
				st.CodeMissingSince = o.Now
			}
			st.Phase = CodeMissing
		}
	}
	if st.Phase == CodeMissing && o.Unreachable == "" && !st.CodeMissingSince.IsZero() && o.Now.Sub(st.CodeMissingSince) >= codeMissingAfter && !st.Alerted["code"] {
		push("code_missing", st.Name+": the shared code directory is empty in its container; it is restarting until the mount is there")
		alertOnce("code", fmt.Sprintf("%s: the shared code directory is empty in its container (NFS not mounted?) — it restarts until the share is there", st.Name))
	}

	// A subscription that refused the agent is not fought with restarts.
	if st.Phase == Disabled {
		return st, nil
	}
	for _, e := range o.Events {
		switch {
		case st.SessionID != "" && e.Session != "" && e.Session != st.SessionID:
		case e.Event == "Stop", e.Event == "PostToolUse":
			st = apiBack(st)
		case e.Event == "ContinueGaveUp":
			alertOnce("gave_up", fmt.Sprintf("%s stopped on API errors 100 times and is no longer woken — fleetctl attach %s", st.Name, st.Name))
		}
		if e.Event != "StopFailure" {
			continue
		}
		switch kind := e.ErrorType(); kind {
		case "billing_error", "account_on_hold": // a refused login is fleetd's to judge (daemon/signedout.go)
			// Only the agent's own session speaks for its subscription: a
			// claude it runs in a tool call has no login there, and fails.
			if st.SessionID != "" && e.Session != "" && e.Session != st.SessionID {
				continue
			}
			st.Phase, st.DisabledReason = Disabled, kind
			push("disabled", st.Name+" disabled: "+kind)
			alertOnce("disabled", fmt.Sprintf("%s disabled: %s — its subscription needs you", st.Name, kind))
			return st, acts
		case "rate_limit":
			until := st.Quota.FiveHourResets
			if !until.After(o.Now) {
				until = o.Now.Add(th.CoolingDefault)
			}
			if st.Phase != Cooling {
				push("cooling", fmt.Sprintf("%s rate-limited until %s", st.Name, until.Format(time.Kitchen)))
			}
			st.Phase, st.CoolingUntil, st.CarriedOn = Cooling, until, false
			st = apiBack(st)
		case "server_error", "overloaded", "unknown":
			if st.SessionID != "" && e.Session != "" && e.Session != st.SessionID {
				continue
			}
			st.APIError, st.APIErrorAt = kind, o.Now
			st.Alerted["api_error"] = true
		}
	}

	if o.Unreachable != "" {
		// Not down: unknown. At boot fleetd starts before the network, and a
		// host that cannot be asked has said nothing about its containers.
		if st.UnreachableSince.IsZero() {
			st.UnreachableSince = o.Now
		}
		if st.OutOfReach(o.Now) && !st.Alerted["unreachable"] {
			push("unreachable", fmt.Sprintf("%s: its host has been out of reach since %s", st.Name, st.UnreachableSince.Format(time.Kitchen)))
			alertOnce("unreachable", fmt.Sprintf("fleetd cannot reach %s — its agents are not seen until it is back", o.Unreachable))
		}
		return st, acts
	}
	st.UnreachableSince = time.Time{}
	delete(st.Alerted, "unreachable")

	if !o.ContainerUp && o.Sibling {
		// Slot 1 starts the container, and says it is down; fleetd shows
		// its siblings in the phase it has.
		if st.Phase != CodeMissing {
			st.Phase = Down
		}
		return st, acts
	}
	if !o.ContainerUp {
		if o.ContainerFailed != "" {
			// Docker could not start the container (after a power cut: a
			// bind of the code share before the share was mounted), and its
			// restart policy never retries that. Start it again, every
			// startEvery, until it runs. A container someone stopped carries
			// no error, and one `fleetctl down` removed is not there at all.
			if st.StartFailing.IsZero() {
				st.StartFailing = o.Now
			}
			if o.Now.Sub(st.StartTried) >= startEvery {
				st.StartTried = o.Now
				acts = append(acts, Action{Kind: Start, Reason: o.ContainerFailed})
			}
			if o.Now.Sub(st.StartFailing) >= startAlertAfter {
				alertOnce("start", fmt.Sprintf("%s's container will not start: %s", st.Name, dockerCause(o.ContainerFailed)))
			}
		}
		if st.Phase == CodeMissing {
			return st, acts // between restarts: still waiting on the mount
		}
		if st.Phase != Down && o.ContainerFailed == "" { // one fleetd is starting is not news yet (startAlertAfter)
			push("down", st.Name+"'s container is not running")
		}
		st.Phase = Down
		return st, acts
	}
	st.StartTried, st.StartFailing = time.Time{}, time.Time{}
	delete(st.Alerted, "start")

	// Which session is the agent's: the one the pane runs, else the one named
	// for the agent. Every other session in the container is a stray.
	var mine *observe.Agent
	for i, s := range o.Sessions {
		if s.Name == st.Name && (o.PanePID == 0 || s.PID == o.PanePID) {
			mine = &o.Sessions[i]
			break
		}
	}
	// Failing that, the session the agent's own records name — never archive
	// the agent's own session as a stray because a pid did not line up.
	own := func(sid string) bool { return sid != "" && (sid == o.CurrentSession || sid == st.SessionID) }
	if mine == nil {
		for i, s := range o.Sessions {
			if own(s.SessionID) {
				mine = &o.Sessions[i]
				break
			}
		}
	}
	for _, s := range o.Sessions {
		if (mine != nil && s.SessionID == mine.SessionID) || own(s.SessionID) || s.Activity() != "idle" {
			continue
		}
		acts = append(acts, Action{Kind: ArchiveStray, Session: s.SessionID, PID: s.PID, Reason: ReasonStray})
	}

	// The agent's turns, from its hooks. They are read here, before any
	// early return, because they outlive a power cut on the agent's volume:
	// a Stop written just before one must close the turn, not leave it open
	// to be taken for cut short. A turn begun since the last tick ran in the
	// process seen then.
	for _, e := range o.Events {
		if e.Session == "" || !(own(e.Session) || (mine != nil && e.Session == mine.SessionID)) {
			continue
		}
		st.CarriedOn = st.Phase == Cooling && (st.CarriedOn || slices.Contains(turnEvents, e.Event))
		if e.Event == "StopFailure" && e.ErrorType() == "rate_limit" {
			st.CarriedOn = false
		}
		switch e.Event {
		case "UserPromptSubmit":
			st.TurnOpen, st.TurnProc = true, firstOf(st.Proc, o.Proc)
			st.Prompted = e.Session
			st.HookIdle = false
		case "PreToolUse", "PostToolUse", "PostToolUseFailure":
			st.HookIdle, st.Prompted = false, e.Session
		case "Stop", "StopFailure":
			st.TurnOpen = false
			st.HookIdle, st.Prompted = true, ""
		}
	}

	if d := Dialog(o.Screen); mine == nil && o.PaneAlive && d != "" {
		// A dialog is open and no session has registered behind it: it hears
		// nothing, and restarting the pane would only open it again. Tell
		// the operator, once, with the way in.
		st.PaneOrphanSince = time.Time{}
		if st.WaitingSince.IsZero() {
			st.WaitingSince = o.Now
		}
		if o.Now.Sub(st.WaitingSince) >= stuckAfter && !st.Alerted["stuck"] {
			push("stuck", fmt.Sprintf("%s is waiting on %q and hears no messages", st.Name, d))
			alertOnce("stuck", fmt.Sprintf("%s is stuck on %q — fleetctl attach %s", st.Name, d, st.Name))
		}
		return st, acts
	}
	if mine == nil && o.PaneAlive {
		// A live pane with no session yet is usually claude starting up.
		if st.PaneOrphanSince.IsZero() {
			st.PaneOrphanSince = o.Now
		}
		if o.Now.Sub(st.PaneOrphanSince) < paneGrace {
			return st, acts
		}
	}
	if mine == nil || !o.PaneAlive {
		st.PaneOrphanSince = time.Time{}
		st = restart(th, st, o, &acts, push, alertOnce)
		return st, acts
	}
	st.PaneOrphanSince = time.Time{}
	st.SessionID = mine.SessionID
	// A new process: the old one died (a power cut, a crash, a container
	// restart) and the session was resumed in this one.
	moved := st.Proc != "" && o.Proc != "" && st.Proc != o.Proc
	if moved {
		st = apiBack(st)
	}
	st.Proc = o.Proc
	if st.Phase == Down || st.Phase == CodeMissing {
		st.Phase = Standby
	}
	delete(st.Alerted, "code") // a session is up: the code is mounted
	st.CodeMissingSince = time.Time{}
	delete(st.Alerted, "crashloop")
	delete(st.Alerted, "home") // a session is up: HOME is writable now
	// A dialog nobody answers leaves the session deaf to messages. Say so,
	// once per episode, after a few minutes: it may be a passing prompt.
	if mine.Activity() == "waiting" && mine.WaitingFor != "" {
		if st.WaitingSince.IsZero() {
			st.WaitingSince = o.Now
		}
		if o.Now.Sub(st.WaitingSince) >= stuckAfter && !st.Alerted["stuck"] {
			push("stuck", fmt.Sprintf("%s is waiting on %q and hears no messages", st.Name, mine.WaitingFor))
			alertOnce("stuck", fmt.Sprintf("%s is stuck on %q — fleetctl attach %s", st.Name, mine.WaitingFor, st.Name))
		}
	} else {
		st.WaitingSince = time.Time{}
		delete(st.Alerted, "stuck")
	}
	busy := mine.Activity() == "busy"
	if !o.Owes {
		st.ReportNudged = false // it wrote back: a later instruction may be nudged again
	}
	if busy || (st.LastBusy.IsZero() && o.TranscriptMTime.IsZero()) {
		st.LastBusy = o.Now // busy now, or never seen: the idle clock starts here
	}
	idleSince := st.LastBusy
	if o.TranscriptMTime.After(idleSince) {
		idleSince = o.TranscriptMTime
	}
	if o.AnsweredAt.After(idleSince) && !o.AnsweredAt.After(o.Now) {
		idleSince = o.AnsweredAt // what it waited for an answer does not count as idleness
	}
	if st.IdleBase.IsZero() {
		st.IdleBase = idleSince
	} else if !st.IdleBase.Equal(idleSince) {
		st.IdleBase, st.IdleAway = idleSince, 0 // it did something: the clock restarted
	}
	idle := max(o.Now.Sub(idleSince)-st.IdleAway, 0) // the host being away is not idleness

	if st.Phase == Cooling {
		if o.Now.Before(st.CoolingUntil) {
			return st, acts // cooling is never stale, and never archived for it
		}
		if _, waits := withoutBanner(screenLines(o.Screen)); waits && !busy && o.Now.Sub(st.CoolingUntil) < carryOnWait {
			return st, acts // Claude Code is about to go on by itself
		}
		st.CoolingUntil = time.Time{}
		if st.Task != "" && !busy && !st.CarriedOn {
			acts = append(acts, Action{Kind: Prompt, Text: "Your rate-limit window has reset. Continue the task you were working on."})
			st.TurnOpen = false // that is its carry-on
		}
		st.CarriedOn = false
	}

	inTurn := st.TurnOpen && !st.HookIdle // before this look: a dialog looks busy by itself
	if busy {
		st.TurnOpen, st.TurnProc = true, o.Proc
	} else {
		// The session is back, idle, in another process than its turn's: the
		// turn was cut short. Or it is back in a new process with its task
		// still owed a word: between turns, it was waiting on a background
		// command of its own, which died with the old process. Either way it
		// is told to carry on, and the outage does not count as idleness.
		// One that had reported and waits on its orchestrator is left be.
		cut := st.TurnOpen && st.TurnProc != "" && o.Proc != "" && st.TurnProc != o.Proc
		if (cut || (moved && o.Owes)) && st.Task != "" && !st.Done {
			acts = append(acts, Action{Kind: Prompt, Reason: PromptResume, Task: st.Task, Text: resumeText(st.Task)})
			push("resumed", fmt.Sprintf("%s was restarted while working on %s and told to carry on", st.Name, st.Task))
			st.LastBusy, idle = o.Now, 0
		}
		if cut || (st.TurnOpen && idle > turnSettle) {
			st.TurnOpen = false                  // over; with no Stop when a person pressed Escape
			if cut || Blocking(o.Screen) == "" { // at a dialog the turn waits
				st.Prompted = ""
			}
		}
	}

	switch {
	case busy:
		st.Phase = Working
	case st.Task != "":
		st.Phase = Waiting
	default:
		st.Phase = Standby
	}
	// A task that is done rotates once its turn is over, though a background
	// command it left keeps the session busy (one that never ends would keep
	// the agent out of the pool for good) — and after doneGrace, regardless.
	doneNow := st.Done && (st.HookIdle || (!st.DoneAt.IsZero() && o.Now.Sub(st.DoneAt) >= doneGrace))
	blocked := Blocking(o.Screen)
	if st.Task != "" {
		delete(st.Alerted, "dialog")
	}
	if st.Task != "" || blocked == "" {
		delete(st.Alerted, "dialog_turn")
	}
	if st.Task != "" || o.Attached || o.Taken != "" || blocked != otherDialog && blocked != SwitchDialog {
		st.DialogSince = time.Time{}
	} else if st.DialogSince.IsZero() {
		st.DialogSince = o.Now
		if inTurn {
			st.Prompted = st.SessionID
		}
	}
	// A dialog can leave the session busy for ever, so this comes first.
	// Not while someone may still need the session: a turn it was given, a
	// question to or from it, a person who has only just left.
	openTurn := st.Prompted != "" && st.Prompted == st.SessionID
	needed := o.Asking || !st.AttachedAt.IsZero() && o.Now.Sub(st.AttachedAt) < leftWait
	stands := !st.DialogSince.IsZero() && o.Now.Sub(st.DialogSince) >= dialogWait && !needed
	if stands && openTurn && !doneNow {
		alertOnce("dialog_turn", fmt.Sprintf("%s has stood in the middle of a turn at %s fleetd does not know for %s: its session is kept, and hears nothing until someone answers: fleetctl attach %s", st.Name, blocked, round(dialogWait), st.Name))
	}
	deaf := stands && !openTurn
	if busy && !doneNow && !deaf {
		st.NudgedAt = time.Time{}
		return st, acts
	}

	if !st.SignedOut.IsZero() && !st.Done { // it can do nothing: that is not idleness, and its task is kept
		st.IdleAway = max(o.Now.Sub(idleSince), 0)
		return st, acts
	}

	// Everything below acts on an idle session only (or a done one, above).
	rotate := func(reason string) {
		acts = append(acts, Action{Kind: Rotate, Session: st.SessionID, Task: st.Task, Reason: reason})
		st.Task, st.Done, st.Phase, st.SessionID = "", false, Standby, "" // the next one is learned when seen
		st.TurnOpen, st.HookIdle, st.DoneAt = false, false, time.Time{}
		st.NudgedAt, st.CompactedAt, st.LastBusy = time.Time{}, 0, o.Now
		st.Model, st.ModelID = "", "" // the last session's, not the fresh one's
		st.IdleBase, st.IdleAway = time.Time{}, 0
		st.DialogSince = time.Time{}
	}
	switch {
	case st.Done:
		rotate(ReasonTaskDone)
		return st, acts
	case deaf:
		rotate(ReasonDialog)
		alertOnce("dialog", fmt.Sprintf("%s had no task and stood at %s fleetd does not know for %s: its session was archived and a fresh one started", st.Name, blocked, round(dialogWait)))
		return st, acts
	case st.Task == "" && idle > th.StandbyIdle && o.TranscriptSize >= th.StandbyMinTranscript:
		rotate(ReasonStale)
		return st, acts
	case st.Task == "" && o.StaleVoice && o.Taken == "" && !st.TurnOpen:
		rotate(ReasonVoice)
		return st, acts
	case st.Task != "" && o.Asking:
		// Waiting on an answer is someone else's to give (fleetd escalates it):
		// not idle on the task, so neither nudged nor given up on.
	case st.Task != "" && idle > th.WaitingArchive:
		task := st.Task
		push("stale", fmt.Sprintf("%s idle %s on %s: archived (worktree kept), back on standby", st.Name, round(idle), task))
		acts = append(acts, Action{Kind: Alert, Text: fmt.Sprintf("%s gave up waiting on %s after %s; its worktree is kept", st.Name, task, round(idle))})
		rotate(ReasonStale)
		return st, acts
	case st.Task != "" && idle > th.WaitingNudge && st.NudgedAt.IsZero():
		st.NudgedAt = o.Now
		push("idle_on_task", fmt.Sprintf("%s idle %s on %s", st.Name, round(idle), st.Task))
	}

	if st.APIError != "" && o.Now.Sub(st.APIErrorAt) < wakeWait {
		return st, acts // its own hook is about to wake it: typing now would continue it twice
	}
	if o.Owes && !o.Asking && st.Task != "" && !st.ReportNudged && idle >= reportNudge {
		st.ReportNudged = true
		acts = append(acts, Action{Kind: Prompt, Text: reportText(st.Task)})
		push("report_nudged", fmt.Sprintf("%s was silent %s on %s with a report owed, and was asked for it", st.Name, round(idle), st.Task))
	}

	if o.TranscriptSize >= th.CompactBytes && o.TranscriptSize > st.CompactedAt+th.CompactBytes/4 {
		st.CompactedAt = o.TranscriptSize
		acts = append(acts, Action{Kind: Compact, Session: st.SessionID})
	}
	return st, acts
}

// wakeWait is past the StopFailure hook's longest wait (claudehooks/continue.sh).
const wakeWait = 6 * time.Minute

// apiBack is st once a turn got somewhere, or its hook's process went: no API error stands.
func apiBack(st State) State {
	st.APIError, st.APIErrorAt = "", time.Time{}
	delete(st.Alerted, "api_error")
	delete(st.Alerted, "gave_up")
	return st
}

// restart handles "no live session": resume the last one, or after repeated
// failures start fresh and say so.
func restart(th config.Thresholds, st State, o Obs, acts *[]Action, push func(string, string), alertOnce func(string, string)) State {
	// A host just back from out of reach, or just booted, is still bringing
	// its mounts and network up: a pane that dies or will not start now says
	// nothing about the session, and is not counted (a host that power-cycles
	// must never close a task as crashed).
	if !st.HostBackAt.IsZero() && o.Now.Sub(st.HostBackAt) < th.HostSettle {
		st.Restarts = nil
		*acts = append(*acts, Action{Kind: Restart, Session: st.SessionID})
		return st
	}
	var recent []time.Time
	for _, t := range st.Restarts {
		if o.Now.Sub(t) < th.RestartWindow {
			recent = append(recent, t)
		}
	}
	if len(recent)+1 >= th.RestartFailures {
		*acts = append(*acts, Action{Kind: Rotate, Session: st.SessionID, Task: st.Task, Reason: ReasonCrashed})
		push("crashed", fmt.Sprintf("%s crash-looped; its session was archived and it starts fresh", st.Name))
		alertOnce("crashloop", fmt.Sprintf("%s failed to start %d times in %s; started fresh", st.Name, len(recent)+1, th.RestartWindow))
		st.Restarts, st.Task, st.Done, st.Phase, st.SessionID = nil, "", false, Standby, ""
		st.TurnOpen = false
		return st
	}
	st.Restarts = append(recent, o.Now)
	*acts = append(*acts, Action{Kind: Restart, Session: st.SessionID})
	return st
}

// bootOf is the host's boot id in a Proc ("<boot id>/<pid>").
func bootOf(proc string) string {
	b, _, _ := strings.Cut(proc, "/")
	return b
}

// trackAway keeps the clocks a host's downtime must not move. While its host
// is out of reach or its container is not running the agent is away; when it
// is seen again the time away is added to IdleAway (idle ignores it) and
// HostBackAt is set, as it is when the host's boot id is not the one last
// seen: either way the host went down, and what failed to start since is
// not a crash (restart).
func trackAway(st State, o Obs) State {
	if o.Unreachable != "" || !o.ContainerUp {
		if st.AwaySince.IsZero() {
			st.AwaySince = o.Now
		}
		return st
	}
	if !st.AwaySince.IsZero() {
		st.IdleAway += o.Now.Sub(st.AwaySince)
		st.AwaySince = time.Time{}
		st.HostBackAt, st.Restarts = o.Now, nil
	}
	if b := bootOf(o.Proc); b != "" {
		if st.BootID != "" && st.BootID != b {
			st.HostBackAt, st.Restarts = o.Now, nil
		}
		st.BootID = b
	}
	return st
}

// observeLine is the status line after another look at it. A turn has measured
// its windows anew since the last look when their values moved, or when the
// session's cost grew, which each answer of the API adds to.
func observeLine(l Line, o Obs) Line {
	s := o.Status
	five, hasFive := s.FiveHour()
	seven, hasSeven := s.SevenDay()
	if !hasFive && !hasSeven {
		return l // a fresh session's: no turn yet
	}
	l.Quota = l.Quota.Known(o.Now)
	q, first := l.Quota, l.Seen.IsZero()
	turned := !first && (s.SessionID == l.Session && s.Cost.TotalCostUSD > l.CostUSD ||
		hasFive && (five.Used != q.FiveHour || !five.Resets.Equal(q.FiveHourResets)) ||
		hasSeven && (seven.Used != q.SevenDay || !seven.Resets.Equal(q.SevenDayResets)))
	l.Session, l.CostUSD, l.Seen = s.SessionID, s.Cost.TotalCostUSD, o.Now
	if !first && !turned {
		return l
	}
	at := o.Now
	if first { // never looked at before: its last turn is as old as the transcript
		if at = o.TranscriptMTime; at.After(o.Now) {
			at = o.Now
		}
	}
	if hasFive {
		q.FiveHour, q.FiveHourResets, q.FiveHourAt, q.FiveHourSource = five.Used, five.Resets, at, SourceStatusline
	}
	if hasSeven {
		q.SevenDay, q.SevenDayResets, q.SevenDayAt, q.SevenDaySource = seven.Used, seven.Resets, at, SourceStatusline
	}
	q.At = time.Time{}
	l.Quota = q.dated(o.Now)
	return l
}

// observeQuota folds the status line's windows into the account's last known
// quota where they are the newer measurement, ages windows out at their
// reset, and sets the quota flags.
func observeQuota(th config.Thresholds, st State, o Obs) State {
	if s := o.Status; s != nil {
		st.Line = observeLine(st.Line, o)
		st.Quota = st.Quota.Known(o.Now).Newest(st.Line.Quota)
		if s.ContextWindow.UsedPercentage != nil {
			st.ContextPct = s.ContextPct()
		}
		st.CostUSD = s.Cost.TotalCostUSD
	}
	st.Quota = st.Quota.Aged(o.Now)
	st.Low = st.Quota.FiveHour >= th.Low5h
	st.Reserved = st.Quota.SevenDay >= th.Reserved7d
	return st
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func round(d time.Duration) string {
	if d >= time.Hour {
		return d.Round(time.Hour).String()
	}
	return d.Round(time.Minute).String()
}
