package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tmuxkeys"
)

// Words that somebody typed into a session's input box and left there keep
// everybody's messages out. Claude Code can put them away itself (ctrl+s), and
// gives them back whole, pastes and pictures too, with the next message that
// is sent. Say does that for words that nobody touched for stashAfter, and
// Claude Code or back brings them back. The desk's file has their mark from
// before they are put away until they are back, so that a fleetd that was
// stopped in between finds them again. They are lost when that Claude Code
// ends meanwhile, and the operators are told (LostWords).
//
// On a doubt the words stay, and the message waits. ctrl+s in a box with words
// while others are put away loses those, and a user's keymap may have it do
// anything: it is pressed only in a Claude Code that was tried, whose keymap
// has nothing on it, on what was just seen, and with nobody at the terminal
// who typed of late. In an empty box it gives back what is put away, or does
// nothing.
var stashAfter = time.Minute

const (
	stashShow = 2 * time.Second  // how long Claude Code may take to show what a ctrl+s did
	stashBack = 10 * time.Second // bounds the way back
	stashHeld = 3 * time.Second  // after which tmux lets keys in again by itself (stashScript)
	stashNote = "draft stashed"  // Claude Code's, right above its input box
)

// draft is what stands in an input box, and since when it was seen there unchanged.
type draft struct {
	box   string
	since time.Time
}

// mayAside says that the words box, in the input box of session name, can be put away.
func (m *Manager) mayAside(ctx context.Context, name, box string) bool {
	m.draftMu.Lock()
	d := m.drafts[name]
	if d.box != box {
		if d = (draft{box, time.Now()}); m.drafts == nil {
			m.drafts = map[string]draft{}
		}
		m.drafts[name] = d
	}
	m.draftMu.Unlock()
	if time.Since(d.since) < stashAfter {
		return false
	}
	if typed, _ := m.marks(ctx, name); typed != "" || m.stash(ctx, name) != "" { // they may be fleetd's own, or a ctrl+s may still be read
		return false
	}
	screen, err := m.screen(ctx, name)
	return err == nil && plainBox(screen) && m.atRest(ctx, name) && m.knowsStash(ctx, name)
}

// stashVersions are the Claude Codes that were tried with all of this. Another
// one may word its note otherwise, or do something else at ctrl+s.
var stashVersions = []string{"2.1.356"}

// plainNote is what may stand above a box whose words can be put away: any
// other note may be how Claude Code says that it has some put away already.
var plainNote = regexp.MustCompile(`^(\S \w+|/effort|draft restored|esc again to clear|ctrl\+r to search history|ctrl\+y to paste deleted text)?$`)

// plainBox says that the input box on screen shows all that is in it, and
// nothing else: its rules are plain, as they are not while it shows a message
// from the history (a person's words wait behind it) or only a part of a tall
// text, and nothing is noted above it that is not known.
func plainBox(screen string) bool {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	var rules []int
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "──") {
			rules = append(rules, i)
		}
	}
	if len(rules) < 2 {
		return false
	}
	top, bottom := rules[len(rules)-2], rules[len(rules)-1]
	for _, i := range []int{top, bottom} {
		if strings.Trim(strings.TrimSpace(lines[i]), "─") != "" {
			return false
		}
	}
	if top == 0 { // the note does not show
		return false
	}
	for note := range strings.SplitSeq(lines[top-1], " · ") {
		if !plainNote.MatchString(strings.TrimSpace(note)) {
			return false
		}
	}
	return true
}

// knowsStash says that ctrl+s puts words away in the Claude Code of session
// name: it is one that was tried, and its user's keymap has nothing on that key.
func (m *Manager) knowsStash(ctx context.Context, name string) bool {
	m.mu.Lock()
	live, err := m.sync(ctx)
	user := ""
	if i := m.find(name); i >= 0 {
		user = m.st.Sessions[i].User
	}
	m.mu.Unlock()
	return err == nil && slices.Contains(stashVersions, live[name].version) && m.keymapIsPlain(ctx, user)
}

// keymapScript prints the user's keymap; 3 is none there.
const keymapScript = `f=$HOME/.claude/keybindings.json; [ -e "$f" ] || [ -L "$f" ] || exit 3; exec head -c 1048577 "$f"`

// keymapIsPlain says that nothing in user's keymap is about ctrl+s. One that cannot be read may be.
func (m *Manager) keymapIsPlain(ctx context.Context, user string) bool {
	var b []byte
	var err error
	if user == "" {
		if b, err = os.ReadFile(filepath.Join(m.ClaudeDir, "keybindings.json")); errors.Is(err, os.ErrNotExist) {
			_, err := os.Lstat(filepath.Join(m.ClaudeDir, "keybindings.json"))
			return errors.Is(err, os.ErrNotExist)
		}
	} else {
		b, err = m.runAs(ctx, user, nil, keymapScript)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 3 {
			return true
		}
	}
	var all any
	return err == nil && json.Unmarshal(b, &all) == nil && !aboutCtrlS(all)
}

// ctrlS is a key s with another held, alone or in a chord, however that one is written.
var ctrlS = regexp.MustCompile(`(?i)[+-]\s*s(\s|$)|\^s|\x13`)

func aboutCtrlS(v any) bool {
	switch v := v.(type) {
	case string:
		return ctrlS.MatchString(v)
	case []any:
		return slices.ContainsFunc(v, aboutCtrlS)
	case map[string]any:
		for k, x := range v {
			if ctrlS.MatchString(k) || aboutCtrlS(x) {
				return true
			}
		}
	}
	return false
}

// stashScript presses ctrl+s in pane $1, only if its screen still ends in what
// is on stdin and nobody who may type there did for $2 seconds; else it prints
// "moved". tmux takes no keys for the pane from before the last look until the
// ctrl+s, which goes in with the same command that lets keys in again: so none
// can come in between. Should this script be ended there, tmux lets them in
// after 3 seconds. What a person types in that moment, some 0.2 s, is dropped.
// From $3 on it is tmux.
const stashScript = tmuxkeys.Sh + `want=$(cat); pane=$1; rest=$2; shift 2
[ "$("$@" display-message -p -t "$pane" '#{pane_in_mode}#{pane_input_off}')" = 00 ] || { echo moved; exit 0; }
"$@" run-shell -b -d 3 -t "$pane" -C "select-pane -e -t '$pane'" || exit 1
"$@" select-pane -d -t "$pane" || exit 1
sleep 0.15
left=$(($(date +%s) - rest))
ok=1
now=$("$@" capture-pane -p -t "$pane") || ok=
case "$now" in "$want"|*"
$want") ;; *) ok= ;; esac
typed=$("$@" list-clients -t "$pane" -F '#{client_readonly} #{client_activity}') || ok=
while read -r only at; do
	[ -z "$at" ] || [ "$only" = 1 ] || [ "$at" -lt "$left" ] || ok=
done <<EOF
$typed
EOF
if [ -z "$ok" ]; then "$@" select-pane -e -t "$pane"; echo moved; exit 0; fi
keys "$@" select-pane -e -t "$pane" ';' send-keys -t "$pane" C-s || { "$@" select-pane -e -t "$pane"; exit 1; }`

// pressStash presses ctrl+s on a screen that ends in from. ErrNotTaking when it was not pressed.
// It waits until tmux has let keys in for the one before: else it would do so in the middle of this one.
func (m *Manager) pressStash(ctx context.Context, name, from string) error {
	m.draftMu.Lock()
	last := m.stashAt[name]
	m.draftMu.Unlock()
	if wait := time.Until(last.Add(stashHeld)); wait > 0 && pause(ctx, wait) != nil {
		return fmt.Errorf("%w: there was no time to wait for the ctrl+s before", ErrNotTaking)
	}
	defer func() {
		m.draftMu.Lock()
		defer m.draftMu.Unlock()
		if m.stashAt == nil {
			m.stashAt = map[string]time.Time{}
		}
		m.stashAt[name] = time.Now() // tmux began to count before
	}()
	out, err := m.runIn(ctx, from, append([]string{"/bin/sh", "-c", stashScript, "sh", "=" + name + ":", strconv.Itoa(int(stashAfter / time.Second)), m.Tmux}, m.tmuxArgs()...))
	if err != nil {
		return fmt.Errorf("tmux: %w", err)
	}
	if strings.TrimSpace(string(out)) == "moved" {
		return fmt.Errorf("%w: somebody is at its terminal", ErrNotTaking)
	}
	return nil
}

// atRest says that nobody who may type in session name did so for stashAfter.
func (m *Manager) atRest(ctx context.Context, name string) bool {
	out, err := m.tmux(ctx, "list-clients", "-t", "="+name, "-F", "#{client_readonly} #{client_activity}")
	if err != nil {
		return false
	}
	for l := range strings.Lines(string(out)) {
		only, at, _ := strings.Cut(strings.TrimSpace(l), " ")
		if s, err := strconv.ParseInt(at, 10, 64); only != "1" && (err != nil || time.Since(time.Unix(s, 0)) < stashAfter) {
			return false
		}
	}
	return true
}

// stashed says that Claude Code shows that it has words put away.
func (m *Manager) stashed(ctx context.Context, name string) (bool, error) {
	screen, err := m.screen(ctx, name)
	if err != nil {
		return false, err
	}
	_, from, err := readBox(screen)
	if err != nil {
		return false, err
	}
	lines := strings.Split(strings.TrimRight(strings.TrimSuffix(screen, from), "\n"), "\n")
	return strings.Contains(lines[len(lines)-1], stashNote), nil
}

// aside puts the words box, which somebody left in the input box of session
// name, away to make room for text. When it does not, they stand there as before.
func (m *Manager) aside(ctx context.Context, name, box, text string) bool {
	if loose(box) == loose(text) || !m.mayAside(ctx, name, box) {
		return false
	}
	now, from, err := m.inputBox(ctx, name)
	if err != nil || now != box || m.setStash(ctx, name, markOf(loose(box))) != nil {
		return false
	}
	if err = m.pressStash(ctx, name, from); errors.Is(err, ErrNotTaking) {
		_ = m.setStash(ctx, name, "")
	} else if err == nil {
		for end := time.Now().Add(stashShow); time.Now().Before(end) && pause(ctx, askEvery) == nil; {
			if now, _, err = m.inputBox(ctx, name); err != nil || now != "" {
				continue
			}
			if is, err := m.stashed(ctx, name); err == nil && is {
				m.sawStash(name)
				return true
			}
		}
	}
	m.draftMu.Lock() // not at every look
	m.drafts[name] = draft{box, time.Now()}
	m.draftMu.Unlock()
	m.back(ctx, name)
	return false
}

// back brings the words that aside put away back into the input box of session
// name, unless Claude Code did. While they cannot be, for a dialog or somebody
// at the terminal, the desk keeps their mark and Run tries again.
func (m *Manager) back(ctx context.Context, name string) {
	mark := m.stash(ctx, name)
	if mark == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stashBack)
	defer cancel()
	for pressed := 0; ; {
		for end := time.Now().Add(stashShow); ; {
			box, _, err := m.inputBox(ctx, name)
			if err != nil && !errors.Is(err, ErrNotTaking) {
				return
			}
			if err == nil && box != "" {
				theirs := markOf(loose(box)) == mark
				if theirs && !m.mayForget(name) { // Claude Code may read the ctrl+s only later
					return
				}
				if is, err := m.stashed(ctx, name); err == nil && !is || theirs {
					_ = m.setStash(ctx, name, "")
				} // else others' words are in the box: Claude Code gives these back once those are sent
				return
			}
			if !time.Now().Before(end) {
				if err != nil {
					return // a dialog
				}
				break
			}
			if pause(ctx, askEvery) != nil {
				return
			}
		}
		is, err := m.stashed(ctx, name)
		if err != nil {
			return
		}
		if is {
			m.sawStash(name)
		}
		if pressed > 0 && is { // it may read that ctrl+s only later: a second one would put them away again
			return
		}
		if pressed > 0 {
			m.logf("%s: words from its input box that were put away for a message did not come back: its Claude Code has none any more", name)
			_ = m.setStash(ctx, name, "")
			return
		}
		box, from, err := m.inputBox(ctx, name)
		if err != nil || box != "" || !m.atRest(ctx, name) || !m.knowsStash(ctx, name) {
			return
		}
		switch err := m.pressStash(ctx, name, from); {
		case err == nil:
			pressed++
		case !errors.Is(err, ErrNotTaking): // else its screen had just changed, and nothing was pressed: look again
			return
		}
	}
}

// allBack brings back what a fleetd left put away, or could not bring back then.
func (m *Manager) allBack(ctx context.Context) {
	var names []string
	m.mu.Lock()
	m.loadAll()
	for _, r := range m.st.Sessions {
		if r.Aside != nil {
			names = append(names, r.Name)
		}
	}
	m.mu.Unlock()
	for _, name := range names {
		func() {
			ctx, cancel := context.WithTimeout(ctx, stashBack)
			defer cancel()
			if leave, err := m.saying.enter(ctx, name); err == nil {
				defer leave()
				m.back(ctx, name)
			}
		}()
	}
}

// aside is what the desk keeps of words that are put away: their mark, never
// the words, and the Claude Code that has them (0 when it is not known).
type aside struct {
	Mark  string `json:"mark"`
	PID   int    `json:"pid,omitempty"`
	Start string `json:"start,omitempty"`
	// Seen is that Claude Code showed that it has them, and At when the desk was to put them away.
	Seen bool      `json:"seen,omitempty"`
	At   time.Time `json:"at,omitzero"`
}

// stashLate is how long after a ctrl+s that did nothing it may still do it: a
// Claude Code that hangs reads its keys once it goes on.
const stashLate = 2 * time.Minute

// sawStash notes that Claude Code showed that it has the words of session name.
func (m *Manager) sawStash(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.find(name); i >= 0 && m.st.Sessions[i].Aside != nil && !m.st.Sessions[i].Aside.Seen {
		m.st.Sessions[i].Aside.Seen = true
		m.save()
	}
}

// mayForget says that words of session name that stand in its box are back, or were never away.
func (m *Manager) mayForget(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.find(name)
	return i < 0 || m.st.Sessions[i].Aside == nil || m.st.Sessions[i].Aside.Seen || time.Since(m.st.Sessions[i].Aside.At) > stashLate
}

// gone says that the Claude Code that had the words has ended.
func (a *aside) gone() bool {
	if a.PID == 0 {
		return false
	}
	start, ok := procStart(a.PID)
	return !ok || !sameStart(a.Start, start)
}

// LostWords says that words which somebody had typed in Session, and had not
// sent, went with its Claude Code while they were put away.
type LostWords struct {
	Session fleetapi.DeskSession `json:"session"`
	At      time.Time            `json:"at"`
}

// maxLost bounds the losses that wait to be told.
const maxLost = 50

// lose notes that the words put away in r are lost. m.mu is held; the caller saves.
func (m *Manager) lose(r *record) {
	r.Aside = nil
	m.logf("%s: words from its input box that were put away for a message are lost: its Claude Code ended", r.Name)
	m.st.Lost = append(m.st.Lost, LostWords{r.view(), m.Now()})
	m.st.Lost = m.st.Lost[max(0, len(m.st.Lost)-maxLost):]
}

// LostWords are the losses that nobody was told of yet.
func (m *Manager) LostWords() []LostWords {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	return slices.Clone(m.st.Lost)
}

// ToldLost forgets a loss that was told.
func (m *Manager) ToldLost(l LostWords) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st.Lost = slices.DeleteFunc(m.st.Lost, func(o LostWords) bool { return o.Session.Name == l.Session.Name && o.At.Equal(l.At) })
	m.save()
}

// stash is the mark of the words that are put away in session name, "" for none.
func (m *Manager) stash(_ context.Context, name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	if i := m.find(name); i >= 0 && m.st.Sessions[i].Aside != nil {
		return m.st.Sessions[i].Aside.Mark
	}
	return ""
}

func (m *Manager) setStash(ctx context.Context, name, mark string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	live, err := m.sync(context.WithoutCancel(ctx))
	if err != nil && mark != "" {
		return err
	}
	i := m.find(name)
	if i < 0 {
		return missingf("%w %q", ErrNoSession, name)
	}
	r := &m.st.Sessions[i]
	r.Aside = nil
	if mark != "" {
		r.Aside = &aside{Mark: mark, At: time.Now()}
		if pid := live[name].proc; pid != 0 {
			if start, ok := procStart(pid); ok {
				r.Aside.PID, r.Aside.Start = pid, start
			}
		}
	}
	return m.write()
}

// isBack says that box holds the words that were put away in session name, and
// so none of the message that they made room for: that was sent.
func (m *Manager) isBack(ctx context.Context, name, box string) bool {
	mark := m.stash(ctx, name)
	return mark != "" && mark == markOf(loose(box))
}
