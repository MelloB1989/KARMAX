package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// modelFamilies are the aliases Claude Code takes for /model and --model.
var modelFamilies = []string{"sonnet", "opus", "haiku"}

// modelID is a full model id, as typed: letters, digits, dots and dashes,
// and an optional context suffix such as [1m]. Nothing else reaches the pane.
var modelID = regexp.MustCompile(`^[a-z0-9][a-z0-9.\-]*(\[[0-9a-z]+\])?$`)

// NormalizeModel checks a model name the operator gave: sonnet, opus,
// haiku or a full id. Aliases are lowercased.
func NormalizeModel(s string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(s))
	if !modelID.MatchString(m) {
		return "", fmt.Errorf("%w: model %q: want sonnet, opus, haiku or a full model id", ErrBadInput, s)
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
// name) is the model wanted: an alias matches its family, a full id matches
// the live id, which may lack a date suffix.
func modelIs(want, id, display string) bool {
	if id == "" && display == "" {
		return false
	}
	id, display = strings.ToLower(id), strings.ToLower(display)
	want = strings.TrimSuffix(want, "[1m]")
	if want == family(want) {
		return strings.Contains(id, want) || strings.Contains(display, want)
	}
	return id != "" && (strings.HasPrefix(want, id) || strings.HasPrefix(id, want)) || strings.EqualFold(display, want)
}

// modelAskGrace is how long a session has, after it is asked for a model,
// to show it on the status line before you are told it did not take.
const modelAskGrace = 2 * time.Minute

// ModelReply is fleetctl model's answer.
type ModelReply struct {
	Agent string `json:"agent"`
	// Default is the model in fleet.yaml, Override the one set with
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
// else its override, else the fleet.yaml default; "" for the CLI's own.
func (f *Fleet) wantedModel(name string, st reconcile.State) ModelReply {
	r := ModelReply{Agent: name, Default: f.worker(name).Model, Live: st.Model}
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

// applyModel types /model into an idle session whose model is not the one
// wanted, once per change (and once more in each fresh session or process).
// It returns the state to keep. A session that was asked and still shows
// another model after modelAskGrace is alerted once.
func (f *Fleet) applyModel(ctx context.Context, name string, b Box, st reconcile.State, status bool, idle bool, now time.Time) reconcile.State {
	if st.SessionID == "" || st.Done {
		return st
	}
	want := f.wantedModel(name, st).Wanted
	key := st.SessionID + "/" + st.Proc
	if want == "" || (status && modelIs(want, st.ModelID, st.Model)) {
		if status && want != "" {
			delete(st.Alerted, "model")
		}
		return st
	}
	if !status {
		return st // the live model is not known yet: no status line from this session
	}
	if st.ModelAsked == want && st.ModelAskedKey == key {
		f.answerSwitch(ctx, name, b)
		if now.Sub(st.ModelAskedAt) >= modelAskGrace && !st.Alerted["model"] && f.notify != nil {
			if st.Alerted == nil {
				st.Alerted = map[string]bool{}
			}
			st.Alerted["model"] = true
			text := fmt.Sprintf("%s was asked for %s and still shows %s", name, want, st.Model)
			if f.firstAlert(text, now) {
				if err := f.notify.Notify(ctx, text); err != nil {
					f.Log("alert %s: %v", name, err)
				}
			}
			f.event(name, "fleet.alert", "", map[string]string{"text": text})
		}
		return st
	}
	if !idle {
		return st // never mid-turn
	}
	if err := b.Prompt(ctx, "/model "+want); err != nil {
		f.Log("model %s: %v", name, err)
		return st // asked again next tick
	}
	f.event(name, "fleet.model", st.SessionID, map[string]string{"model": want, "was": st.Model})
	st.ModelAsked, st.ModelAskedKey, st.ModelAskedAt = want, key, now
	return st
}

// setModelNow switches a session to its task's model before the brief goes in, so the task starts on it, and waits
// until the screen shows the switch (switchModel). A fresh session's model is never taken as known.
func (f *Fleet) setModelNow(ctx context.Context, name string) error {
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	st := f.State(name)
	want := f.wantedModel(name, st).Wanted
	if want == "" || (st.SessionID != "" && modelIs(want, st.ModelID, st.Model)) {
		return nil
	}
	if err := f.switchModel(ctx, f.box(name), want); err != nil {
		if text := name + "'s pane shows a model switch dialog fleetd does not know; it pressed nothing, and its task was not briefed"; errors.Is(err, errUnknownDialog) && f.firstAlert(text, time.Now()) {
			f.alert(ctx, name, text)
		}
		return fmt.Errorf("model %s for %s: %w", want, name, err)
	}
	f.event(name, "fleet.model", st.SessionID, map[string]string{"model": want, "was": st.Model})
	st.ModelAsked, st.ModelAskedKey, st.ModelAskedAt = want, st.SessionID+"/"+st.Proc, time.Now()
	f.setState(st)
	return nil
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
	yesLabel     = regexp.MustCompile(`^Yes, switch to \S.*$`)
	dialogHint   = regexp.MustCompile(`^(Enter|↵)\b[^·]*·\s*Esc to \w+( · .*)?$`)
)

// dialogFoot is how many lines of note a dialog may have under its title: more, and the title is in the transcript.
const dialogFoot = 10

var errUnknownDialog = errors.New("the screen shows a switch dialog fleetd does not know; it pressed nothing")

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
// followed by exactly the options 1 (selected, "Yes, switch to …") and 2 ("No…"), and after them nothing but a key hint.
func switchYes(screen string) (string, bool) {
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
	return "1", true
}

// noSession is tmux saying the session (or its server) is not there: a session that was just rotated is not up yet.
func noSession(err error) bool {
	m := err.Error()
	return strings.Contains(m, "can't find session") || strings.Contains(m, "no server running")
}

// switchModel types /model want once the pane has its input box, answers yes to the switch dialog, and returns once
// a line other than the command itself shows the model's family.
func (f *Fleet) switchModel(ctx context.Context, b Box, want string) error {
	fam := cmp.Or(family(strings.ToLower(want)), strings.ToLower(want))
	start := time.Now()
	deadline := start.Add(f.modelWait)
	typed, answered := false, 0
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
			key, ok := switchYes(screen)
			if !ok {
				return errUnknownDialog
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
			err := b.Prompt(ctx, "/model "+want)
			if err != nil && !errors.Is(err, agent.ErrDialog) {
				return err
			}
			typed = err == nil
		case typed && showsModel(screen, fam):
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the screen did not show the switch in %s", f.modelWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(f.modelPoll):
		}
	}
}

// answerSwitch answers yes when the pane shows the switch dialog a /model of the tick's opened.
func (f *Fleet) answerSwitch(ctx context.Context, name string, b Box) {
	screen, err := b.Peek(ctx, 40)
	if err != nil || !showsSwitch(screen) {
		return
	}
	key, ok := switchYes(screen)
	if !ok {
		if text := name + "'s pane shows a model switch dialog fleetd does not know; it pressed nothing: answer it in the pane"; f.firstAlert(text, time.Now()) {
			f.alert(ctx, name, text)
		}
		return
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

// showsModel says a line of the screen other than the /model command names the model's family.
func showsModel(screen, fam string) bool {
	for _, l := range strings.Split(strings.ToLower(screen), "\n") {
		if strings.Contains(l, fam) && !strings.Contains(l, "/model") {
			return true
		}
	}
	return false
}
