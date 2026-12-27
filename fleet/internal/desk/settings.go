package desk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// What a session's Claude Code runs with, and switching it. Claude Code's
// "/model <name>" and "/effort <level>" save what they set as the default of
// the OS user's every new session. The dialog of a bare /model does not when
// it is left with s, "to use this session only", and it sets both: that is the
// only form used here, and s the only key that decides.

const (
	setSteps   = 60 // keys for one switch, at most
	setMoved   = 3  // times in a row that the dialog may change right before a key
	setAct     = time.Minute
	setMenu    = 10 * time.Second // for the dialog to open, and for its outcome
	modelsFor  = time.Hour        // how long what Claude Code said of its models holds
	modelsWait = 20 * time.Second // for it to say so
	modelsNot  = time.Minute      // before it is asked again after a failure
)

// modelList is what the installed Claude Code says it has.
type modelList struct {
	mu     sync.Mutex
	all    []claudemodels.Model
	until  time.Time
	asking bool
	done   map[string]switched // by Claude Code session
}

// Models are the models of the installed Claude Code, nil while they are not
// known. It never waits: they are read in the background.
func (m *Manager) Models() []claudemodels.Model {
	l := &m.models
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.asking && !time.Now().Before(l.until) {
		l.asking = true
		go func() {
			var got []claudemodels.Model
			err := panics.Caught("desk: Claude Code's models", m.logf, func() (err error) {
				got, err = m.askModels()
				return err
			})
			l.mu.Lock()
			defer l.mu.Unlock()
			l.asking, l.until = false, time.Now().Add(modelsFor)
			if err != nil {
				l.until = time.Now().Add(modelsNot)
				m.logf("Claude Code's models: %v", err)
				return
			}
			l.all = got
		}()
	}
	return l.all
}

func (m *Manager) askModels() ([]claudemodels.Model, error) {
	ctx, cancel := context.WithTimeout(context.Background(), modelsWait)
	defer cancel()
	out, err := m.runIn(ctx, claudemodels.Ask, append([]string{m.Claude}, claudemodels.Args...))
	if err != nil {
		return nil, err
	}
	return claudemodels.Parse(bytes.NewReader(out))
}

var (
	// saidModel and saidEffort are how Claude Code confirms a switch, on its screen and in its transcript.
	saidModel  = regexp.MustCompile("^Set model to `?([^`\n]+?)`?(?: \\(default\\)`?)?(?: for this session only| and saved as |$)")
	saidEffort = regexp.MustCompile("(?:^Set effort level to |with )`?(low|medium|high|xhigh|max)\\b")
	stdoutTag  = regexp.MustCompile(`(?s)<local-command-stdout>(.*?)</local-command-stdout>`)
	flagModel  = regexp.MustCompile(`(?:^| )--model[ =]([^\s'"]+)`)
	flagEffort = regexp.MustCompile(`(?:^| )--effort[ =](low|medium|high|xhigh|max)\b`)
)

// Settings is the model and the effort that Claude Code session claude of an
// OS user ("" is fleetd's own) runs with: as its last answer had them, or a
// switch after it, or else the flags it was started with. What none of them
// says is left out.
func (m *Manager) Settings(ctx context.Context, user, claude string) (out fleetapi.ChatSettings, err error) {
	b, err := m.transcriptTail(ctx, user, claude, askTail)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	model, effort, at := ranWith(b)
	m.models.mu.Lock()
	if s, ok := m.models.done[claude]; ok && s.at.After(at) {
		model, effort = cmp.Or(s.model, model), cmp.Or(s.effort, effort)
	}
	m.models.mu.Unlock()
	if model == "" || effort == "" {
		m.mu.Lock()
		for _, r := range m.st.Sessions {
			if r.Claude != claude {
				continue
			}
			if g := flagModel.FindStringSubmatch(r.Command); g != nil && model == "" {
				model = g[1]
			}
			if g := flagEffort.FindStringSubmatch(r.Command); g != nil && effort == "" {
				effort = g[1]
			}
		}
		m.mu.Unlock()
	}
	out.Effort = effort
	if model != "" {
		out.Model = &fleetapi.ChatModel{ID: model, Label: model}
		if k, ok := modelNamed(claudemodels.Named(m.Models()), model); ok {
			*out.Model = fleetapi.ChatModel{ID: k.ID, Label: k.Label}
		}
	}
	return out, nil
}

// RanWith is the model and the effort that a transcript's end says, by the names of known.
func RanWith(b []byte, known []claudemodels.Model) (out fleetapi.ChatSettings) {
	model, effort, _ := ranWith(b)
	out.Effort = effort
	if model != "" {
		out.Model = &fleetapi.ChatModel{ID: model, Label: model}
		if k, ok := modelNamed(claudemodels.Named(known), model); ok {
			*out.Model = fleetapi.ChatModel{ID: k.ID, Label: k.Label}
		}
	}
	return out
}

// ranWith is the model and the effort a transcript's end says, and when its last answer came.
func ranWith(b []byte) (model, effort string, at time.Time) {
	for line := range bytes.Lines(b) {
		if !bytes.Contains(line, []byte(`"assistant"`)) && !bytes.Contains(line, []byte("<local-command-stdout>")) {
			continue
		}
		var l struct {
			Type    string    `json:"type"`
			Side    bool      `json:"isSidechain"`
			Effort  string    `json:"effort"`
			Time    time.Time `json:"timestamp"`
			Message *struct {
				Model   string          `json:"model"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &l) != nil || l.Side || l.Message == nil {
			continue
		}
		if l.Type == "assistant" {
			if l.Message.Model != "" && l.Message.Model != "<synthetic>" {
				model, effort, at = l.Message.Model, l.Effort, l.Time
			}
			continue
		}
		var text string
		if l.Type != "user" || json.Unmarshal(l.Message.Content, &text) != nil {
			continue
		}
		g := stdoutTag.FindStringSubmatch(text)
		if g == nil || !strings.HasPrefix(text, "<local-command-stdout>") {
			continue
		}
		if s := saidModel.FindStringSubmatch(g[1]); s != nil {
			model = s[1]
		}
		if s := saidEffort.FindStringSubmatch(g[1]); s != nil {
			effort = s[1]
		}
	}
	if !slices.Contains(claudemodels.Efforts, effort) {
		effort = ""
	}
	return model, effort, at
}

// modelNamed is the model that Claude Code calls name in one of its ways: the
// short or full name, its label, or "Haiku 5.5" for claude-haiku-5-5.
func modelNamed(known []claudemodels.Model, name string) (claudemodels.Model, bool) {
	if k, ok := claudemodels.Find(known, name); ok {
		return k, true
	}
	name = strings.TrimSuffix(name, " (default)")
	if i := slices.IndexFunc(known, func(k claudemodels.Model) bool { return strings.EqualFold(k.Label, name) }); i >= 0 {
		return known[i], true
	}
	word := letters(name)
	i := slices.IndexFunc(known, func(k claudemodels.Model) bool {
		return word != "" && letters(strings.TrimPrefix(k.Resolved, "claude-")) == word
	})
	if i < 0 {
		return claudemodels.Model{}, false
	}
	return known[i], true
}

func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

// Switch has session name's Claude Code run with another model, effort or
// both from its next turn on, for that session alone. Only one that is idle,
// asks nothing and has an empty input box is switched (ErrNotTaking). may, when
// given, is asked right before the first key.
func (m *Manager) Switch(ctx context.Context, name string, want fleetapi.ChatSet, may func() error) error {
	known := m.Models()
	if len(known) == 0 {
		return fmt.Errorf("%w: its Claude Code has not said yet which models it has: try again", ErrNotTaking)
	}
	d := menu{effort: want.Effort}
	if want.Model != "" {
		k, ok := claudemodels.Find(claudemodels.Named(known), want.Model)
		if !ok {
			return invalidf("model %q: Claude Code here has none by that name", want.Model)
		}
		d.model = &k
	}
	if want.Effort != "" && !slices.Contains(claudemodels.Efforts, want.Effort) {
		return invalidf("effort %q: want one of %s", want.Effort, strings.Join(claudemodels.Efforts, ", "))
	}
	if want.Model == "" && want.Effort == "" {
		return invalidf("nothing to switch: give a model or an effort")
	}
	leave, err := m.saying.enter(ctx, name)
	if err != nil {
		return err
	}
	defer leave()
	if err := m.idle(ctx, name); err != nil {
		return err
	}
	if may != nil {
		if err := may(); err != nil {
			return err
		}
	}
	// One act, as in Say: a dialog left open would hold the session.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setAct)
	defer cancel()
	before, err := m.screen(ctx, name)
	if err != nil {
		return err
	}
	d.before = aboveBox(before)
	if err := m.openMenu(ctx, name); err != nil {
		return err
	}
	if err := m.useMenu(ctx, name, &d); err != nil {
		return m.leaveMenu(ctx, name, err)
	}
	m.remember(m.claudeOf(name), d)
	m.touch()
	return nil
}

// claudeOf is the Claude Code session that session name holds.
func (m *Manager) claudeOf(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.find(name); i >= 0 {
		return m.st.Sessions[i].Claude
	}
	return ""
}

// switched is a switch that was done: the transcript does not always have it before the next answer.
type switched struct {
	model, effort string
	at            time.Time
}

func (m *Manager) remember(claude string, d menu) {
	l := &m.models
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for id, s := range l.done { // the next answer is in the transcript long before
		if now.Sub(s.at) > 24*time.Hour {
			delete(l.done, id)
		}
	}
	if l.done == nil {
		l.done = map[string]switched{}
	}
	s := l.done[claude] // a switch of the effort alone leaves the model of an earlier one
	s.effort, s.at = cmp.Or(d.saidEffort, d.effort), now
	if d.model != nil {
		s.model = d.model.ID
	} else if d.saidModel != "" {
		s.model = d.saidModel
	}
	l.done[claude] = s
}

// idle is nil when session name's Claude Code has nothing to do and nobody types in its empty box.
func (m *Manager) idle(ctx context.Context, name string) error {
	if _, err := m.takes(ctx, name); err != nil {
		return err
	}
	if err := m.rests(ctx, name); err != nil {
		return err
	}
	box, _, err := m.inputBox(ctx, name)
	if err == nil && box != "" {
		err = errTyping
	}
	return err
}

// rests is nil when session name's Claude Code says that it is idle.
func (m *Manager) rests(ctx context.Context, name string) error {
	p, up, err := m.paneOf(ctx, name)
	if err == nil && (!up || p.status != fleetapi.StatusIdle) {
		err = fmt.Errorf("%w: it is at work; switch when it is done", ErrNotTaking)
	}
	return err
}

// paneOf is session name's pane as it is now.
func (m *Manager) paneOf(ctx context.Context, name string) (p pane, up bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	live, err := m.sync(ctx)
	p, up = live[name]
	return p, up, err
}

const menuCommand = "/model"

// openMenu types /model into the empty input box and sends it once it stands there alone.
func (m *Manager) openMenu(ctx context.Context, name string) error {
	screen, err := m.screen(ctx, name)
	if err != nil {
		return err
	}
	// Looked at anew, and pressed only on what was looked at.
	was, from := commandBox(screen)
	if box, _, err := m.inputBox(ctx, name); err != nil {
		return err
	} else if box != "" || from == "" {
		return errTyping
	}
	if err := m.askPress(ctx, name, from, askKey{key: menuCommand}); err != nil {
		return err
	}
	for deadline := time.Now().Add(setMenu); ; {
		screen, err := m.screen(ctx, name)
		if err != nil {
			return err
		}
		box, at := commandBox(screen)
		if box == menuCommand {
			// A turn may have begun since: a peer's message, or a task of its own that ended.
			if err := m.rests(ctx, name); err != nil {
				m.clearCommand(ctx, name)
				return err
			}
			// What it completes to is drawn below it a moment later, /model itself first: then this is pressed again.
			if err := m.askPress(ctx, name, at, askKey{key: "Enter"}); err == nil || !errors.Is(err, ErrNotTaking) {
				return err
			}
		}
		// Until it is drawn, the box is empty or has what Claude Code suggested.
		if !time.Now().Before(deadline) || box != "" && box != was && !strings.HasPrefix(menuCommand, box) {
			m.clearCommand(ctx, name)
			return errTyping
		}
		if err := pause(ctx, askEvery); err != nil {
			return err
		}
	}
}

// commandBox is what stands in the input box, a command too, and the screen from the box on.
func commandBox(screen string) (box, from string) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i > 0; i-- {
		if rest, ok := strings.CutPrefix(lines[i], "❯"); ok && strings.HasPrefix(lines[i-1], "──") {
			return strings.TrimSpace(rest), strings.Join(lines[i-1:], "\n")
		}
	}
	return "", ""
}

// clearCommand takes a /model that was not sent back out of the box, and nothing else.
func (m *Manager) clearCommand(ctx context.Context, name string) {
	screen, err := m.screen(ctx, name)
	if err != nil {
		return
	}
	if box, from := commandBox(screen); box != "" && strings.HasPrefix(menuCommand, box) {
		_ = m.askPress(ctx, name, from, askKey{key: "C-u"})
	}
}

// useMenu presses the keys of the dialog until Claude Code says what it set.
func (m *Manager) useMenu(ctx context.Context, name string, d *menu) error {
	deadline := time.Now().Add(setMenu)
	odd, looks, moved := "", 0, 0
	for steps := 0; steps < setSteps; {
		screen, err := m.screen(ctx, name)
		if err != nil {
			return err
		}
		if d.sent {
			if done, err := d.outcome(screen); done {
				return err
			}
		}
		from := fromMenu(screen)
		was := d.sent
		k, err := d.next(from)
		if err != nil { // it may be half drawn: only a screen that stays so is one fleetd does not know
			if from != odd {
				odd, looks = from, 0
			}
			if looks++; looks > askLooks || !time.Now().Before(deadline) {
				return err
			}
			if err := pause(ctx, askEvery); err != nil {
				return err
			}
			continue
		}
		if k.key == "" { // not drawn yet
			if d.sent && !time.Now().Before(deadline) {
				return fmt.Errorf("%w: the switch was typed, and its Claude Code does not confirm it", ErrNotTaking)
			}
			if !time.Now().Before(deadline) {
				return fmt.Errorf("%w: its /model dialog does not show, or not as fleetd knows it", ErrNotTaking)
			}
			if err := pause(ctx, askEvery); err != nil {
				return err
			}
			continue
		}
		if err := m.askPress(ctx, name, from, k); err != nil {
			// Not pressed: it was drawn anew in between, or somebody else is at it.
			if moved++; moved > setMoved || !errors.Is(err, ErrNotTaking) {
				return err
			}
			d.sent = was
			continue
		}
		moved = 0
		steps, deadline = steps+1, time.Now().Add(setMenu)
		if err := m.menuMoved(ctx, name, from); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: its /model dialog does not come to an end", ErrNotTaking)
}

func (m *Manager) menuMoved(ctx context.Context, name, from string) error {
	for deadline := time.Now().Add(setMenu); time.Now().Before(deadline); {
		if err := pause(ctx, askEvery); err != nil {
			return err
		}
		screen, err := m.screen(ctx, name)
		if err != nil {
			return err
		}
		if fromMenu(screen) != from {
			return nil
		}
	}
	return fmt.Errorf("%w: its /model dialog does not take the keys", ErrNotTaking)
}

// leaveMenu ends a switch that failed with cause and did open a dialog. It
// takes back only what is surely its own: Escape goes once to a /model dialog,
// and once to the question that follows it, while the screen shows that and
// Claude Code says that a dialog, no question and no turn, holds the session.
// The error says what became of the dialog.
func (m *Manager) leaveMenu(ctx context.Context, name string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setMenu)
	defer cancel()
	version, pressed := "", map[string]bool{}
	for range askLooks {
		screen, err := m.screen(ctx, name)
		if err != nil {
			break
		}
		if _, box := commandBox(screen); box != "" { // the input line is back
			if len(pressed) == 0 {
				return cause
			}
			m.logf("%s: closed the /model dialog of Claude Code %s with Escape: %v", name, version, cause)
			return fmt.Errorf("%w; fleetd closed the dialog with Escape", cause)
		}
		p, _, err := m.paneOf(ctx, name)
		if err != nil {
			break
		}
		version = cmp.Or(p.version, version, "(version not known)")
		if title, from := ownMenu(screen); from != "" && p.dialog && !pressed[title] {
			if err := m.askPress(ctx, name, from, askKey{key: "Escape"}); err == nil {
				pressed[title] = true
			} else if !errors.Is(err, ErrNotTaking) {
				break
			}
		}
		if pause(ctx, askEvery) != nil {
			break
		}
	}
	did := "fleetd cannot tell that it is its own /model dialog and pressed nothing"
	if len(pressed) > 0 {
		did = "fleetd pressed Escape and its input line did not come back"
	}
	m.logf("%s: a dialog of Claude Code %s stands open after a switch: %s: %v", name, cmp.Or(version, "(version not known)"), did, cause)
	return fmt.Errorf("%w; a dialog is open at its terminal and holds the session until somebody closes it there: %s", cause, did)
}

// ownMenu is a screen from the last rule on, and the title there, when that is
// a /model dialog or its question, however the rest of it is drawn.
func ownMenu(screen string) (title, from string) {
	lines := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.HasPrefix(lines[i], "▔▔") && !strings.HasPrefix(lines[i], "──") {
			continue
		}
		from = strings.Join(lines[i:], "\n")
		for _, l := range lines[i+1:] {
			if title = strings.ToLower(strings.TrimSpace(l)); title != "" {
				break
			}
		}
		if (title == "select model" || title == "switch model?") && strings.Contains(strings.ToLower(from), "esc to ") {
			return title, from
		}
		break
	}
	return "", ""
}

// fromMenu is a screen from the rule of a /model dialog on, "" when none is its last thing.
func fromMenu(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	if !strings.HasSuffix(lines[len(lines)-1], "esc to cancel") {
		return ""
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "▔▔") {
			for _, l := range lines[i+1:] {
				if t := strings.TrimSpace(l); t != "" {
					if t == "Select model" || t == "Switch model?" {
						return strings.Join(lines[i:], "\n")
					}
					return ""
				}
			}
		}
	}
	return ""
}

// menu is a switch on its way through the /model dialog.
type menu struct {
	model  *claudemodels.Model // nil keeps the one it has
	effort string              // "" keeps it
	row    string              // what the chosen row calls its model
	before string              // the screen above the input box, before the dialog
	sent   bool

	saidModel, saidEffort string // what Claude Code confirmed, as far as it names it
}

var (
	menuRow    = regexp.MustCompile(`^ *(❯)? *(\d+)\. (.+?)(?: (✔))?(?:  +(.*))?$`)
	menuEffort = regexp.MustCompile(`^ *\S (Low|Medium|High|xHigh|Max) effort\b.*←/→ to adjust$`)
)

// next is the next key for the dialog that from shows, none while there is no dialog.
func (d *menu) next(from string) (askKey, error) {
	if from == "" {
		return askKey{}, nil
	}
	lines := strings.Split(from, "\n")
	type row struct{ name, about string }
	var rows []row
	cursor, effort := -1, ""
	for _, l := range lines {
		if g := menuRow.FindStringSubmatch(l); g != nil && g[2] == fmt.Sprint(len(rows)+1) {
			if g[1] != "" {
				cursor = len(rows)
			}
			rows = append(rows, row{g[3], strings.TrimSpace(strings.TrimPrefix(g[5], "✔"))})
		} else if g := menuEffort.FindStringSubmatch(l); g != nil {
			effort = strings.ToLower(g[1])
		}
	}
	other := fmt.Errorf("%w: its /model dialog is not as fleetd knows it", ErrNotTaking)
	if cursor < 0 {
		return askKey{}, other
	}
	if strings.Contains(from, "Switch model?") {
		if !d.sent || cursor != 0 || !strings.HasPrefix(rows[0].name, "Yes, switch to ") {
			return askKey{}, other
		}
		return askKey{key: "Enter"}, nil
	}
	if d.sent {
		return askKey{}, nil // it is on its way out
	}
	if !strings.Contains(lines[len(lines)-1], "s to use this session only") {
		return askKey{}, fmt.Errorf("%w: its Claude Code has no switch for one session alone", ErrNotTaking)
	}
	if d.model != nil {
		to := slices.IndexFunc(rows, func(r row) bool {
			about, _, _ := strings.Cut(r.about, " · ")
			return strings.EqualFold(r.name, d.model.ID) || strings.EqualFold(r.name, d.model.Label) || about == d.model.Label
		})
		switch {
		case to < 0:
			return askKey{}, fmt.Errorf("%w: its /model dialog does not offer %s", ErrNotTaking, d.model.Label)
		case cursor < to:
			return askKey{key: "Down"}, nil
		case cursor > to:
			return askKey{key: "Up"}, nil
		}
		d.row, _, _ = strings.Cut(rows[to].about, " · ")
	}
	if d.effort != "" && effort != d.effort {
		have, want := slices.Index(claudemodels.Efforts, effort), slices.Index(claudemodels.Efforts, d.effort)
		switch {
		case have < 0:
			return askKey{}, fmt.Errorf("%w: this model has no effort to set", ErrNotTaking)
		case have < want:
			return askKey{key: "Right"}, nil
		default:
			return askKey{key: "Left"}, nil
		}
	}
	d.sent = true
	return askKey{key: "s"}, nil
}

// outcome is what Claude Code says it set, in its last word on the screen; done once it has.
func (d *menu) outcome(screen string) (done bool, err error) {
	if _, box := commandBox(screen); fromMenu(screen) != "" || box == "" { // without the box, it is not drawn to its end
		return false, nil
	}
	above := aboveBox(screen)
	if above == d.before { // what stood there is of another switch
		return false, nil
	}
	i := strings.LastIndex(above, "Set model to ")
	if strings.LastIndex(above, "Kept model as ") > i {
		return true, fmt.Errorf("%w: its Claude Code kept what it had", ErrNotTaking)
	}
	if i < 0 {
		return false, nil
	}
	said := strings.Join(strings.Fields(above[i:]), " ")
	if len(said) > 200 {
		said = said[:200]
	}
	e := saidEffort.FindStringSubmatch(said)
	switch {
	case strings.Contains(said, "saved as your default"):
		return true, errors.New("Claude Code says it saved the switch as the OS user's default")
	case !strings.Contains(said, "for this session only"):
		return false, nil
	case d.row != "" && !strings.HasPrefix(said, "Set model to "+d.row), d.effort != "" && e != nil && e[1] != d.effort:
		return true, fmt.Errorf("%w: its Claude Code says: %.80s", ErrNotTaking, said)
	}
	if g := saidModel.FindStringSubmatch(said); g != nil {
		d.saidModel = g[1]
	}
	if e != nil {
		d.saidEffort = e[1]
	}
	return true, nil
}

// aboveBox is a screen above its input box, all of it when it has none.
func aboveBox(screen string) string {
	if _, from := commandBox(screen); from != "" {
		return strings.TrimSuffix(screen, from)
	}
	return screen
}
