package desk

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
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
// while others are put away loses those: it is pressed only on what was just
// seen, and with nobody at the terminal who typed of late. In an empty box it
// gives back what is put away, or does nothing.
var stashAfter = time.Minute

const (
	stashShow = 2 * time.Second  // how long Claude Code may take to show what a ctrl+s did
	stashBack = 10 * time.Second // bounds the way back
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
	if _, _, _, is := scrolled(box); is { // it could not be told whether they came back whole
		return false
	}
	if typed, _ := m.marks(ctx, name); typed != "" { // they may be fleetd's own
		return false
	}
	stashed, err := m.stashed(ctx, name)
	return err == nil && !stashed && m.atRest(ctx, name)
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
	if err = m.askPress(ctx, name, from, askKey{key: "C-s"}); err == nil {
		for end := time.Now().Add(stashShow); time.Now().Before(end) && pause(ctx, askEvery) == nil; {
			if now, _, err = m.inputBox(ctx, name); err != nil || now != "" {
				continue
			}
			if is, err := m.stashed(ctx, name); err == nil && is {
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
				if is, err := m.stashed(ctx, name); err == nil && !is || markOf(loose(box)) == mark {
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
		if pressed > 0 && !is {
			m.logf("%s: words from its input box that were put away for a message did not come back: its Claude Code has none any more", name)
			_ = m.setStash(ctx, name, "")
			return
		}
		box, from, err := m.inputBox(ctx, name)
		if err != nil || box != "" || !m.atRest(ctx, name) {
			return
		}
		switch err := m.askPress(ctx, name, from, askKey{key: "C-s"}); {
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
		r.Aside = &aside{Mark: mark}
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
