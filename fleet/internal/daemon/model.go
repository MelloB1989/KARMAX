package daemon

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// modelFamilies are the aliases Claude Code takes for /model and --model.
var modelFamilies = []string{"sonnet", "opus", "haiku", "fable"}

// modelPins are the versions the image pins the aliases to (ANTHROPIC_DEFAULT_*_MODEL in packaging/fleet/home/settings.json;
// a test keeps the two the same). An alias that is not pinned means any version of its family.
var modelPins = map[string]string{"opus": "claude-opus-5-6", "sonnet": "claude-sonnet-5-6"}

var (
	modelDate    = regexp.MustCompile(`-\d{8}$`)
	shownVersion = regexp.MustCompile(`^[ -](\d+(?:[.-]\d{1,2}\b)?)`)
	modelVersion = regexp.MustCompile(`^-(\d+)(?:-(\d+))?$`)
)

// bareModel is a model id without its context suffix and date.
func bareModel(m string) string {
	m, _, _ = strings.Cut(strings.ToLower(m), "[")
	return modelDate.ReplaceAllString(m, "")
}

// modelLabel is what Claude Code calls a model on the screen, in lower case: its family and the version it must show with,
// "" when any will do.
func modelLabel(want string) (fam, version string) {
	want = bareModel(want)
	fam = family(want)
	if fam == "" {
		return want, ""
	}
	if p := modelPins[want]; p != "" {
		want = p
	}
	if m := modelVersion.FindStringSubmatch(want[strings.Index(want, fam)+len(fam):]); m != nil {
		version = strings.TrimSuffix(m[1]+"."+m[2], ".")
	}
	return fam, version
}

// names says how text names the model wanted: exact, in its version (or in any, when any will do), bare, with no version
// said, or other, in another version of its family.
func names(text, want string) (exact, bare, other bool) {
	fam, version := modelLabel(want)
	text = strings.ToLower(text)
	if version == "" {
		return strings.Contains(text, fam), false, false
	}
	for rest := text; ; {
		i := strings.Index(rest, fam)
		if i < 0 {
			return exact, bare, other
		}
		rest = rest[i+len(fam):]
		m := shownVersion.FindStringSubmatch(rest)
		switch {
		case m == nil:
			bare = true
		case strings.ReplaceAll(m[1], "-", ".") == version:
			exact = true
		default:
			other = true
		}
	}
}

// modelID is a full model id, as typed: letters, digits, dots and dashes,
// and an optional context suffix such as [1m]. Nothing else reaches the pane.
var modelID = regexp.MustCompile(`^[a-z0-9][a-z0-9.\-]*(\[[0-9a-z]+\])?$`)

// NormalizeModel checks a model name the operator gave: sonnet, opus,
// haiku, fable or a full id in one of these families. fleetd could not tell
// from the status line whether any other (opusplan, best) took. Aliases are
// lowercased.
func NormalizeModel(s string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(s))
	fam := family(m)
	if !modelID.MatchString(m) || fam == "" || (bareModel(m) != fam && !strings.Contains(m, "claude-")) {
		return "", fmt.Errorf("%w: model %q: want sonnet, opus, haiku, fable or a full model id", ErrBadInput, s)
	}
	return m, nil
}

// family is the alias a model name is in ("" when it is in none).
func family(m string) string {
	for _, f := range modelFamilies {
		if strings.Contains(m, f) {
			return f
		}
	}
	return ""
}

// ModelAllowed reports whether an agent's models: list allows m: the same
// name, or an alias and a full id in its family.
func ModelAllowed(list []string, m string) bool {
	for _, e := range list {
		e = strings.ToLower(e)
		if e == m || (e == family(m) && family(e) == e) || (m == family(m) && family(e) == m) {
			return true
		}
	}
	return false
}

// modelIs reports whether the live model (the status line's id and display
// name) is the model wanted. An alias means the version it is pinned to; a
// date or context suffix does not count.
func modelIs(want, id, display string) bool {
	if id == "" {
		exact, bare, _ := names(display, want)
		return exact || bare
	}
	want, id = bareModel(want), bareModel(id)
	if p := modelPins[want]; p != "" {
		want = p
	}
	if want == family(want) {
		return family(id) == want
	}
	return id == want || strings.EqualFold(display, want)
}

// modelAskGrace is how long a session has, after it is asked for a model,
// to show it on the status line before you are told it did not take.
const modelAskGrace = 2 * time.Minute

// modelAskAgain is how long after an ask that did not take an idle session is
// asked again, and modelAskMax how often it is asked before it is left at that
// and you are told.
const (
	modelAskAgain = 10 * time.Minute
	modelAskMax   = 3
)

// handsAway is how long after a person was last seen at the pane a change of
// model still counts as theirs: the status line may show it a tick late.
const handsAway = 2 * time.Minute

// ModelReply is fleetctl model's answer.
type ModelReply struct {
	Agent string `json:"agent"`
	// Default is the model in fleet.yaml, else config.BuiltInModel, Override the one set with
	// fleetctl model, Task the open task's (run --model).
	Default  string `json:"default,omitempty"`
	Override string `json:"override,omitempty"`
	Task     string `json:"task,omitempty"`
	// Wanted is the one of those that applies; Live is what the status
	// line showed last.
	Wanted string `json:"wanted,omitempty"`
	Live   string `json:"live,omitempty"`
}

// wantedModel is the model an agent's session should run: its open task's,
// else its override, else the fleet.yaml default, else the built-in one its models: list allows.
func (f *Fleet) wantedModel(name string, st reconcile.State) ModelReply {
	w := f.worker(name)
	r := ModelReply{Agent: name, Default: firstNonEmpty(w.Model, config.BuiltInModel(w.Models)), Live: st.Model}
	var err error
	if r.Override, err = f.db.ModelOverride(name); err != nil {
		f.Log("ledger: model override of %s: %v", name, err)
	}
	if st.Task != "" && !st.Done {
		if t, err := f.db.Task(st.Task); err == nil && t.Closed.IsZero() {
			r.Task = t.Model
		}
	}
	r.Wanted = firstNonEmpty(r.Task, r.Override, r.Default)
	return r
}

// Model says which model an agent is set to run and which it does.
func (f *Fleet) Model(name string) (ModelReply, error) {
	if err := f.known(name); err != nil {
		return ModelReply{}, err
	}
	return f.wantedModel(name, f.State(name)), nil
}

// SetModel sets an agent's model override, which the ledger keeps across
// restarts; an empty model clears it. fleetd types it into the session at
// the next idle tick.
func (f *Fleet) SetModel(name, model string, now time.Time) error {
	if err := f.known(name); err != nil {
		return fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	if model != "" {
		var err error
		if model, err = NormalizeModel(model); err != nil {
			return err
		}
	}
	if err := f.db.SetModelOverride(name, model, now); err != nil {
		return err
	}
	f.event(name, "fleet.model_set", "", map[string]string{"model": model})
	return nil
}

// pickedByHand notes that the session went from model was to one that is not wanted while a person was at its pane.
func (f *Fleet) pickedByHand(name string, st reconcile.State, was string, now time.Time) reconcile.State {
	if was == "" || was == st.ModelID || st.AttachedAt.IsZero() || now.Sub(st.AttachedAt) > handsAway {
		return st
	}
	st.ModelHand, st.ModelHandSession, st.ModelHandWant = "", "", ""
	if want := f.wantedModel(name, st).Wanted; !modelIs(want, st.ModelID, st.Model) {
		st.ModelHand, st.ModelHandSession, st.ModelHandWant = st.ModelID, st.SessionID, want
	}
	return st
}

// byHand says the session runs a model a person picked there, and what is wanted has not changed since.
func byHand(st reconcile.State, want string) bool {
	return st.ModelHand != "" && st.ModelHand == st.ModelID && st.ModelHandSession == st.SessionID && st.ModelHandWant == want
}

// askedHere says this session, in this process, was asked for want.
func askedHere(st reconcile.State, want string) bool {
	return st.ModelAsked == want && st.ModelAskedKey == st.SessionID+"/"+st.Proc
}

// clearSwitch gets a session past a switch dialog that applyModel does not answer, for it did not ask in this process
// (a restart brought the session back at it) or the live model is not known (no status line, known is false). The dialog
// for the model wanted gets its yes; one for another model is left, and the tick asks for the right one after it. A
// person's pane gets no key until they have been away for handsAway. It reports whether it dealt with a dialog.
func (f *Fleet) clearSwitch(ctx context.Context, name string, b Box, st reconcile.State, o reconcile.Obs, known bool, now time.Time) bool {
	if !o.ContainerUp || o.Unreachable != "" || st.Done || o.Attached || o.Taken != "" || reconcile.Blocking(o.Screen) != reconcile.SwitchDialog {
		return false
	}
	want := f.wantedModel(name, st).Wanted
	if known && askedHere(st, want) || !st.AttachedAt.IsZero() && now.Sub(st.AttachedAt) < handsAway {
		return false
	}
	screen, err := b.Peek(ctx, 40)
	if err != nil || !showsSwitch(screen) {
		return false
	}
	if otherSwitch(screen, want) {
		f.leaveSwitch(ctx, name)
	} else {
		f.answerSwitch(ctx, name, b, want)
	}
	return true
}

// applyModel types /model into an idle session whose model is not the one
// wanted, once per change (and once more in each fresh session or process),
// and again, up to modelAskMax times, when it did not take for modelAskAgain;
// then it alerts once. A model a person picked at the pane stays, and nothing
// is typed while a person is at it. It returns the state to keep.
func (f *Fleet) applyModel(ctx context.Context, name string, b Box, st reconcile.State, status bool, idle bool, now time.Time) reconcile.State {
	if st.SessionID == "" || st.Done || !status {
		return st // or the live model is not known yet: no status line from this session
	}
	want := f.wantedModel(name, st).Wanted
	key := st.SessionID + "/" + st.Proc
	if modelIs(want, st.ModelID, st.Model) {
		delete(st.Alerted, "model")
		st.ModelAsked, st.ModelAskedKey, st.ModelAsks, st.ModelTook = "", "", 0, false // should it run another later, that is a new ask
		return st
	}
	if byHand(st, want) {
		return st
	}
	asked := askedHere(st, want)
	if asked && (st.ModelAsks >= modelAskMax || !idle || now.Sub(st.ModelAskedAt) < modelAskAgain) {
		if !st.AttachedAt.Equal(now) { // else the dialog is that person's to answer
			f.answerSwitch(ctx, name, b, want)
		}
		if st.ModelAsks >= modelAskMax && now.Sub(st.ModelAskedAt) >= modelAskGrace {
			f.modelAlert(ctx, name, &st, "model", fmt.Sprintf("%s was asked for %s and still shows %s", name, want, st.Model), now)
		}
		return st
	}
	if !idle {
		return st // never mid-turn
	}
	why, err := b.Taken(ctx)
	if err != nil {
		f.Log("model %s: %v", name, err)
		return st
	}
	if why != "" {
		return st // draftAlert tells you of a draft nobody is there to send
	}
	if err := b.Prompt(ctx, "/model "+want); err != nil {
		f.Log("model %s: %v", name, err)
		return st // asked again next tick
	}
	f.event(name, "fleet.model", st.SessionID, map[string]string{"model": want, "was": st.Model})
	if !asked {
		st.ModelAsks = 0
		delete(st.Alerted, "model")
	}
	st.ModelAsked, st.ModelAskedKey, st.ModelAskedAt, st.ModelTook = want, key, now, false
	st.ModelAsks++
	return st
}

// modelAlert tells you once of a model that is not the one wanted, until it is.
func (f *Fleet) modelAlert(ctx context.Context, name string, st *reconcile.State, kind, text string, now time.Time) {
	if st.Alerted[kind] || f.notify == nil {
		return
	}
	if st.Alerted == nil {
		st.Alerted = map[string]bool{}
	}
	st.Alerted[kind] = true
	if f.firstAlert(text, now) {
		if err := f.notify.Notify(ctx, text); err != nil {
			f.Log("alert %s: %v", name, err)
		}
	}
	f.event(name, "fleet.alert", "", map[string]string{"text": text})
}

// setModelNow switches a session to its task's model before the brief goes in, so the task starts on it, and waits
// until the screen shows the switch (switchModel). A fresh session's model is never taken as known. undone is what did
// not happen when it fails, for the alert. patient waits for a person to leave the pane; else that is *paneTaken at once.
func (f *Fleet) setModelNow(ctx context.Context, name, undone string, patient bool) error {
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	st := f.State(name)
	want := f.wantedModel(name, st).Wanted
	if want == "" || (st.SessionID != "" && modelIs(want, st.ModelID, st.Model)) {
		return nil
	}
	key := st.SessionID + "/" + st.Proc
	if st.SessionID != "" && st.ModelTook && st.ModelAsked == want && st.ModelAskedKey == key && time.Since(st.ModelAskedAt) < modelAskGrace {
		return nil // switched a moment ago: the status line has yet to show it
	}
	if err := f.switchModel(ctx, f.box(name), want, patient); err != nil {
		f.leaveSwitch(ctx, name)
		if held := (*paneTaken)(nil); errors.As(err, &held) {
			st.Taken = held.why // so that the next pick passes it over; the tick looks again
			f.setState(st)
		}
		if text := name + "'s pane shows a model switch dialog fleetd does not know; it did not confirm it, and " + undone; errors.Is(err, errUnknownDialog) && f.firstAlert(text, time.Now()) {
			f.alert(ctx, name, text)
		}
		return fmt.Errorf("model %s for %s: %w", want, name, err)
	}
	f.event(name, "fleet.model", st.SessionID, map[string]string{"model": want, "was": st.Model})
	st.ModelAsked, st.ModelAskedKey, st.ModelAskedAt, st.ModelAsks, st.ModelTook = want, key, time.Now(), 1, true
	st.ModelHand, st.ModelHandSession, st.ModelHandWant = "", "", ""
	f.setState(st)
	return nil
}

// idleSession says the session takes a /model: up, with no turn under way and no dialog open.
func idleSession(st reconcile.State) bool {
	return (st.Phase == reconcile.Standby || st.Phase == reconcile.Waiting) && st.WaitingSince.IsZero()
}

// modelWhenIdle switches an idle session before a follow-up, or an assignment's text, starts its next turn. That is not
// lost to a switch that fails: the failure is logged, and the tick asks again and alerts. Nor does it wait for a person
// to leave the pane, or undo the model they picked there.
func (f *Fleet) modelWhenIdle(ctx context.Context, name string) {
	st := f.State(name)
	if st.SessionID == "" || st.Done || !idleSession(st) || f.unable(name) != nil || f.parkedTask(name) != "" {
		return
	}
	if want := f.wantedModel(name, st).Wanted; modelIs(want, st.ModelID, st.Model) || byHand(st, want) {
		return
	}
	if err := f.setModelNow(ctx, name, "its message went in on the model it had", false); err != nil {
		f.Log("message to %s: %v", name, err)
	}
}

// paneTaken is a /model not typed because the pane is a person's (Box.Taken).
type paneTaken struct{ why string }

func (e *paneTaken) Error() string { return e.why + ", so /model was not typed" }
func (e *paneTaken) Unwrap() error { return ErrConflict }

// modelFor is the model a new task runs on: its own, else the agent's.
func (f *Fleet) modelFor(name, model string) string {
	return firstNonEmpty(model, f.wantedModel(name, reconcile.State{}).Wanted)
}

// notSwitched is a brief that was not typed because its session is not on the task's model.
type notSwitched struct{ err error }

func (e *notSwitched) Error() string { return e.err.Error() }
func (e *notSwitched) Unwrap() error { return e.err }

// needsSwitch says a free session must get a /model before a task that wants model ("" for none) is briefed. Without one
// a session whose model is not known yet runs the agent's default, and one that would not take its model is left at that:
// you were told, and the task named no model.
func (f *Fleet) needsSwitch(name string, st reconcile.State, model string) bool {
	want := f.modelFor(name, model)
	if st.SessionID == "" || st.Model == "" {
		return model != "" || want != f.wantedModel(name, st).Default
	}
	if modelIs(want, st.ModelID, st.Model) {
		return false
	}
	return model != "" || st.ModelAsks < modelAskMax || st.ModelAsked != want || st.ModelAskedKey != st.SessionID+"/"+st.Proc
}

// briefModel puts a session on its task's model before the brief. A task that named no model still goes in when the
// screen does not show the switch in time, but not into a pane a person has, or under a dialog.
func (f *Fleet) briefModel(ctx context.Context, name, model string, patient bool) error {
	if !f.needsSwitch(name, f.State(name), model) {
		return nil
	}
	err := f.setModelNow(ctx, name, "its task was not briefed", patient)
	if err == nil || errors.As(err, new(*paneTaken)) || ctx.Err() != nil {
		return err
	}
	if model != "" || errors.Is(err, errUnknownDialog) || errors.Is(err, errDialogStays) {
		return &notSwitched{err}
	}
	f.Log("brief: %v; it goes in on the model %s has", err, name)
	return nil
}

// draftAlert tells you, once per draft, of one that stands in an idle session's input box with nobody at the pane, and
// was there a tick ago too: fleetd types no /model over it, and no task that needs one goes there.
func (f *Fleet) draftAlert(ctx context.Context, name string, st reconcile.State, o reconcile.Obs, now time.Time) reconcile.State {
	if !o.Draft {
		st.DraftSince, st.DraftTold = time.Time{}, false
		return st
	}
	if st.DraftSince.IsZero() {
		st.DraftSince = now
		return st
	}
	if st.DraftTold || o.Attached || !idleSession(st) {
		return st
	}
	st.DraftTold = true
	f.alert(ctx, name, fmt.Sprintf("a draft stands in %s's input box and nobody is attached: fleetd types no /model there, and passes it over for tasks that need another model. Send or clear it: fleetctl attach %s", name, name))
	return st
}

// modelPoll and modelWait pace switchModel: how often it looks at the screen, and for how long. sessionWait is how
// long it waits for a session that is not there yet (just rotated).
var (
	modelPoll   = 500 * time.Millisecond
	modelWait   = time.Minute
	sessionWait = 30 * time.Second
)

// The switch dialog Claude Code shows when /model would change the model of a conversation under way: its title line,
// its options, and the key hint a version may put under them.
var (
	dialogOption = regexp.MustCompile(`^\s*(❯\s*)?([1-9])\.\s+(.*?)\s*$`)
	yesLabel     = regexp.MustCompile(`^Yes, switch to (\S.*)$`)
	dialogHint   = regexp.MustCompile(`(?i)^(Enter|↵)\b[^·]*·\s*Esc to \w+( · .*)?$`)
)

// dialogFoot is how many lines of note a dialog may have under its title: more, and the title is in the transcript.
const dialogFoot = 10

var (
	errUnknownDialog = errors.New("the screen shows a switch dialog fleetd does not know; it did not confirm it")
	errDialogStays   = errors.New("the switch dialog is still there after its answer")
)

// switchTitle is the line of the screen that is the switch dialog's title, or -1: the last "Switch model?" line, at
// the foot of the screen with no input box under it. The same words in the transcript (a diff, a peer's message) are
// no dialog: the input box and the status line follow them.
func switchTitle(lines []string) int {
	title := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == "Switch model?" {
			title = i
		}
	}
	if title < 0 {
		return -1
	}
	n := 0
	for _, l := range lines[title+1:] {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "──") || strings.HasPrefix(t, "❯") && dialogOption.FindStringSubmatch(t) == nil {
			return -1 // an input box under it: the session takes a prompt, no dialog is up
		}
		if t != "" {
			n++
		}
	}
	if n > dialogFoot {
		return -1
	}
	return title
}

// showsSwitch says the screen shows the switch dialog (switchTitle), known or not.
func showsSwitch(screen string) bool {
	return switchTitle(strings.Split(screen, "\n")) >= 0
}

// switchYes is the key that answers yes to the switch dialog at the foot of screen: "1", only when its notes are
// followed by exactly the options 1 (selected, "Yes, switch to …" the model fleetd asked for, want) and 2 ("No…"), and
// after them nothing but a key hint.
func switchYes(screen, want string) (string, bool) {
	to, ok := switchTo(screen)
	if !ok || want == "" {
		return "", false
	}
	if exact, bare, _ := names(to, want); !exact && !bare {
		return "", false // a switch someone else asked for
	}
	return "1", true
}

// otherSwitch says the screen shows the switch dialog, in the layout fleetd knows, for a model that is not want.
func otherSwitch(screen, want string) bool {
	_, known := switchTo(screen)
	_, yes := switchYes(screen, want)
	return known && !yes
}

// switchTo is the model the switch dialog at the foot of screen would switch to, when its layout is the one switchYes
// describes.
func switchTo(screen string) (string, bool) {
	lines := strings.Split(screen, "\n")
	title := switchTitle(lines)
	if title < 0 {
		return "", false
	}
	var opts [][]string
	for _, l := range lines[title+1:] {
		switch m := dialogOption.FindStringSubmatch(l); {
		case m != nil:
			opts = append(opts, m)
		case strings.TrimSpace(l) == "":
		case len(opts) == 2 && dialogHint.MatchString(strings.TrimSpace(l)):
		case len(opts) > 0:
			return "", false // the options end the dialog
		}
	}
	if len(opts) != 2 || opts[0][2] != "1" || opts[0][1] == "" || !yesLabel.MatchString(opts[0][3]) ||
		opts[1][2] != "2" || !strings.HasPrefix(opts[1][3], "No") {
		return "", false
	}
	return yesLabel.FindStringSubmatch(opts[0][3])[1], true
}

// noSession is tmux saying the session (or its server) is not there: a session that was just rotated is not up yet.
func noSession(err error) bool {
	m := err.Error()
	return strings.Contains(m, "can't find session") || strings.Contains(m, "no server running")
}

// switchModel types /model want once the pane has its input box, answers yes to the switch dialog, and returns once
// the screen shows the model (showsModel). patient as in setModelNow.
func (f *Fleet) switchModel(ctx context.Context, b Box, want string, patient bool) error {
	start := time.Now()
	deadline := start.Add(f.modelWait)
	typed, left, answered, taken := false, false, 0, ""
	for {
		screen, err := b.Peek(ctx, 40)
		switch {
		case err != nil && noSession(err) && time.Since(start) < f.sessionWait:
			screen = "" // not up yet after a rotate: look again
		case err != nil:
			return err
		}
		switch {
		case screen == "":
		case showsSwitch(screen):
			key, ok := switchYes(screen, want)
			leave := !ok && !typed && otherSwitch(screen, want) // it stood there before this /model: left, not answered
			if !ok && !leave {
				return errUnknownDialog
			}
			if taken, err = b.Taken(ctx); err != nil {
				return err
			}
			if taken != "" && !patient {
				return &paneTaken{taken}
			}
			if taken != "" {
				break // never a key into a person's pane
			}
			if leave {
				if !left {
					if err := b.Keys(ctx, "Escape"); err != nil && !errors.Is(err, agent.ErrDialog) {
						return err
					}
					left = true
				}
				break
			}
			if answered < 2 {
				err := b.Keys(ctx, key)
				if err != nil && !errors.Is(err, agent.ErrDialog) {
					return err
				}
				if err == nil {
					answered++
				}
			}
		case !typed && inputBox(screen):
			if taken, err = b.Taken(ctx); err != nil {
				return err
			}
			if taken != "" && !patient {
				return &paneTaken{taken}
			}
			if taken != "" {
				break // it may be free again before the deadline
			}
			err := b.Prompt(ctx, "/model "+want)
			if err != nil && !errors.Is(err, agent.ErrDialog) {
				return err
			}
			typed = err == nil
		case typed && showsModel(screen, want):
			return nil
		}
		if time.Now().After(deadline) {
			if taken != "" {
				return &paneTaken{taken}
			}
			if showsSwitch(screen) {
				return errDialogStays
			}
			return fmt.Errorf("the screen did not show the switch in %s", f.modelWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(f.modelPoll):
		}
	}
}

// leaveSwitch presses Escape at a switch dialog that was not got past, so that it does not hold the session.
func (f *Fleet) leaveSwitch(ctx context.Context, name string) {
	b := f.box(name)
	if screen, err := b.Peek(ctx, 40); err != nil || !showsSwitch(screen) {
		return
	}
	if taken, err := b.Taken(ctx); err != nil || taken != "" {
		return // a person's to answer
	}
	if err := b.Keys(ctx, "Escape"); err != nil {
		f.Log("model %s: leave the switch: %v", name, err)
	}
}

// answerSwitch answers yes when the pane shows the switch dialog the tick's /model want opened.
func (f *Fleet) answerSwitch(ctx context.Context, name string, b Box, want string) {
	screen, err := b.Peek(ctx, 40)
	if err != nil || !showsSwitch(screen) {
		return
	}
	key, ok := switchYes(screen, want)
	if !ok {
		if text := name + "'s pane shows a model switch dialog fleetd does not know; it pressed nothing: answer it in the pane"; f.firstAlert(text, time.Now()) {
			f.alert(ctx, name, text)
		}
		return
	}
	if taken, err := b.Taken(ctx); err != nil || taken != "" {
		return // a person's to answer
	}
	if err := b.Keys(ctx, key); err != nil {
		f.Log("model %s: answer the switch: %v", name, err)
	}
}

// inputBox says the pane shows Claude Code's input box (between two rules): the session is up and takes a prompt.
func inputBox(screen string) bool {
	n := 0
	for _, l := range strings.Split(screen, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "──") {
			n++
		}
	}
	return n >= 2
}

// showsModel says a line of the screen names the model wanted, in its version when a version is shown. Only what is under
// the last /model command counts: what was said before it is not its answer.
func showsModel(screen, want string) bool {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimLeft(lines[i], " ❯>\u00a0"), "/model") {
			lines = lines[i+1:]
			break
		}
	}
	unversioned, wrong := false, false
	for _, l := range lines {
		if strings.Contains(l, "/model") {
			continue
		}
		exact, bare, other := names(l, want)
		if exact {
			return true
		}
		unversioned, wrong = unversioned || bare, wrong || other
	}
	return unversioned && !wrong
}
