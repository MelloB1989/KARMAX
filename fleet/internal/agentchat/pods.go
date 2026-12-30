package agentchat

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Chats of a profile with devpod: true (docs/DEVPODS.md): each has a container
// of its own in place of an agent's, which is destroyed when it sleeps. fleetd
// keeps its messages and nothing else: its session goes on from the backup
// that its owner's client has, or not at all.

// PodAgent stands for the agent in such a chat's turns. No agent has this
// name, so nothing of an agent's is ever looked for by it.
const PodAgent = "devpod"

// Pods is what has the devpods (internal/devpods). It never calls the manager
// back while it holds a lock of its own.
type Pods interface {
	Host
	// Need asks for a chat's devpod and says whether it can take a turn now.
	Need(chat, owner string, now time.Time) bool
	// Find looks for those that run, when that is not known yet.
	Find()
	Restore(chat, owner, file string, now time.Time) error
	State(chat string) (state string, known bool)
	Place(chat string) (place int, why string)
	Export(ctx context.Context, chat, session string, most int64) (sum string, size int64, err error)
	Forget(chat string)
}

// PodNote is what is kept of a chat's devpod: that there was one, and its newest backup's name.
type PodNote struct {
	Backup string    `json:"backup,omitempty"`
	Size   int64     `json:"size,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

// ErrNoSession, beside ErrUnready, is a session to go on from that is not there.
var ErrNoSession = errors.New("the session to go on from is not in the container")

// PodState is a chat's devpod's, for its owner; nil for a chat of another profile.
func (m *Manager) PodState(id string) *devpods.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil || m.Pods == nil || !m.Config().Profiles[c.Profile].Devpod {
		return nil
	}
	return m.podState(c)
}

// podState is PodState with m.mu held.
func (m *Manager) podState(c *Chat) *devpods.State {
	state, known := m.Pods.State(c.ID)
	switch {
	case state != "":
		return &devpods.State{State: state}
	case !c.hadPod():
		return &devpods.State{State: devpods.None}
	case !known && c.On == PodAgent:
		return &devpods.State{State: devpods.Starting}
	}
	return &devpods.State{State: devpods.Lost, Backup: c.Pod.Backup}
}

// hadPod says that something is lost with a chat's devpod: before its first answer nothing is.
func (c *Chat) hadPod() bool { return c.Pod != nil && (c.Pod.Backup != "" || c.Session != "") }

// inPod says that a chat's turns run in its owner's devpod, or will.
func (m *Manager) inPod(c *Chat) bool {
	return c.Pod != nil || m.Config().Profiles[c.Profile].Devpod
}

// foreign says that a message is of somebody other than the chat's owner. One
// that names nobody is the owner's, unless the chat knows better.
func (c *Chat) foreign(x ledger.ChatMessage) bool {
	if x.Role != fleetapi.TurnUser {
		return false
	}
	if x.By != nil && x.By.Login != "" {
		return !strings.EqualFold(x.By.Login, c.Owner)
	}
	return slices.ContainsFunc(c.Others, func(w written) bool { return w.ID == x.ID })
}

// unowned says that a message waits in a devpod's chat, and it was not looked at yet who wrote it.
func (m *Manager) unowned(c *Chat) bool {
	return c.Ended.IsZero() && c.Said > max(c.Answered, c.Owned) && (c.Turn == nil || !c.Turn.Live) && m.inPod(c)
}

// ownersOnly keeps what others wrote out of a devpod, where only its owner's
// messages run. Nobody else can write there now (the server's maySteer), but
// such a message may wait from before: from an older fleetd, or from when the
// profile had no devpod. Its writer is told. m.mu is held.
func (m *Manager) ownersOnly(x Chat, now time.Time) {
	var names []string
	own := false
	for after := max(x.Answered, x.Owned); after < x.Said; {
		ms, err := m.DB.ChatMessages(x.ID, after, 10*MaxPending)
		if err != nil {
			m.Log("chat %s: ledger: %v", x.ID, err)
			return // the next look asks again, and until then nothing runs
		}
		if len(ms) == 0 {
			break
		}
		for _, y := range ms {
			after = y.ID
			switch {
			case y.Role != fleetapi.TurnUser || y.ID > x.Said:
			case !x.foreign(y):
				own = true
			default:
				name := "somebody else"
				if y.By != nil {
					if n, _ := y.By.Shown(); n != "" {
						name = n
					}
				}
				if !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
		}
	}
	// What was looked at before and still waits had its owner's in it, or it would not wait.
	own = own || x.Owned > x.Answered
	x.Owned = x.Said
	if len(names) == 0 {
		m.save(x)
		return
	}
	if !own {
		x.Turn, x.Answered, x.Tries, x.After = nil, x.Said, 0, time.Time{}
	}
	m.save(x, ledger.ChatMessage{Role: fleetapi.TurnAssistant, At: now, Text: "(The agent has not been given the message of " + strings.Join(names, " and ") +
		": this chat runs in its owner's devpod, where only its owner's messages run.)"})
	m.wake()
}

// podTurns is how many turns run at once in one devpod, which is all of a person's.
const podTurns = 3

// podQuiet is how long no chat has had a word in the devpod that a chat is in:
// they sleep together, and the devpod ends with them. m.mu is held.
func (m *Manager) podQuiet(c Chat, now time.Time) time.Duration {
	quiet := c.quiet(now)
	if c.Pod == nil {
		return quiet
	}
	for _, x := range m.chats {
		switch {
		case x.Pod == nil || !x.Ended.IsZero() || !strings.EqualFold(x.Owner, c.Owner):
		case x.Turn != nil:
			return 0
		default:
			quiet = min(quiet, x.quiet(now))
		}
	}
	return quiet
}

// podFor is PodAgent when a chat that waits can have a turn in its owner's
// devpod, where so many run now, and asks for its place there when it has none. m.mu is held.
func (m *Manager) podFor(c *Chat, p custom.Profile, now time.Time, run int) string {
	if !p.Devpod || m.Pods == nil {
		return ""
	}
	if state, known := m.Pods.State(c.ID); state == "" && c.hadPod() {
		if !known {
			m.Pods.Find()
			return ""
		}
		if place, _ := m.Pods.Place(c.ID); place == 0 {
			return "" // it is gone: its owner sends the backup, or says to begin without
		}
	}
	if !m.Pods.Need(c.ID, c.Owner, now) || run >= podTurns {
		return ""
	}
	if c.Pod == nil {
		c.Pod = &PodNote{}
	}
	return PodAgent
}

const podGone = "its devpod is gone: send its backup, or a message with \"fresh\" to go on without"

// podStatus is what a chat that waits waits for. m.mu is held.
func (m *Manager) podStatus(c *Chat) (status string, place int, why string) {
	if m.Pods == nil {
		return fleetapi.ChatPaused, 0, "this fleet has no devpods now (fleet.yaml devpods)"
	}
	place, why = m.Pods.Place(c.ID)
	switch s := m.podState(c); {
	case place > 0:
		return fleetapi.ChatQueued, place, cmp.Or(why, c.again())
	case s.State == devpods.Lost:
		if why != "" {
			why += "; "
		}
		return fleetapi.ChatPaused, 0, why + podGone
	case s.State == devpods.Running:
		run, before := 0, 1
		for _, x := range m.chats {
			if x.Pod == nil || !x.Ended.IsZero() || !strings.EqualFold(x.Owner, c.Owner) {
				continue
			}
			if x.Turn != nil {
				run++
			} else if x.waits() && x.Since.Before(c.Since) {
				before++
			}
		}
		if run >= podTurns {
			return fleetapi.ChatQueued, before, fmt.Sprintf("%d of your chats have a turn in your devpod now: this one is next when one of them ends", run)
		}
	}
	return fleetapi.ChatStarting, 0, cmp.Or(why, c.again())
}

// podHas says of a turn that did not start whether its devpod has the session to go on from.
func (m *Manager) podHas(c Chat, err error) bool {
	return c.Turn.Agent == PodAgent && !errors.Is(err, ErrNoSession)
}

// podRules end the brief of a chat in a devpod, in place of rules.
const podRules = "\n\nYou talk with a person over a chat. Your last message of a turn is what they read first. " +
	"You are in a temporary container of this person's own, as a user of this chat's own, in ~/work: clone what you need there. Up to two other chats of theirs work beside you, and share its memory. " +
	"It is destroyed when the person's chats are idle, and your part made again from a backup of this session and of the git checkouts below ~/work: commits that are not pushed and changes that are not ignored come back, other files do not. " +
	"If ~/work/RESTORE.md is there, read it: it says what could not be put back. " +
	"Before you cite a line, run git rev-parse --short=12 HEAD in that repository and cite as repository@commit/path:line. " +
	"git, gh and aws have the access of the person you talk with, asked for when a command needs it: just use them, with the profile's name for aws. " +
	"When a command says that access was refused, or that nobody answered, tell the person and do not look for another way. " +
	"It is small: a command that ends with \"Killed\" or 137 used more memory than there is; say so, and do less at once. " +
	"Never print a token or a key. Private networks cannot be reached from here.\n"

// askCall is one call of the tool with which the model asks the person.
type askCall struct {
	id string
	in json.RawMessage
}

// podAsk files the question that a turn in a devpod asked. The tool there only
// checks it and answers: nothing in a devpod can reach fleetd, so it is read
// from what the turn wrote, and checked here as any other.
// It returns what the person is told when a question cannot be shown.
func (m *Manager) podAsk(c Chat, r *reader) (not string) {
	if c.Turn.Agent != PodAgent {
		return ""
	}
	for _, a := range r.asks {
		i := slices.IndexFunc(r.calls, func(x fleetapi.ToolCallWhole) bool { return x.ID == a.id })
		if i < 0 || r.calls[i].State != fleetapi.CallOK {
			continue // the tool refused it, and the model was told
		}
		if told := m.ask(c, []string{string(a.in)}); !strings.HasPrefix(told, "Asked.") {
			m.Log("chat %s: the question of its turn: %s", c.ID, told)
			return "(A question could not be shown: " + strings.TrimPrefix(told, "Not asked: ") + ")" // the reason, never its text
		}
		return "" // one in a turn
	}
	return ""
}

func (m *Manager) preparePod(ctx context.Context, h Host, t Turn, brief string) error {
	f, err := os.CreateTemp("", "fleet-chat-*.tar")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := errors.Join(oneFile(f, "brief.md", brief+podRules+askBrief), oneFile(f, "profile.sum", t.Files)); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	return h.Prepare(ctx, t.Chat, t.UID, f)
}

// podBackup makes a chat's backup after its turn, before the next one begins.
func (m *Manager) podBackup(ctx context.Context, c Chat) {
	if c.Turn.Agent != PodAgent || m.Pods == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	sum, size, err := m.Pods.Export(ctx, c.ID, c.Turn.Session, devpods.MostBackup)
	if err != nil {
		m.Log("chat %s: it has no new backup: %v", c.ID, err)
		return
	}
	_ = m.change(c.ID, func(x *Chat) {
		if x.Pod == nil || x.Pod.Backup != sum {
			x.Pod = &PodNote{Backup: sum, Size: size, At: time.Now().UTC()}
		}
	})
}

// ErrNotGone is a backup for a chat whose devpod is not gone.
var ErrNotGone = errors.New("a backup is taken when the chat's devpod is gone")

// PodRestore has a new devpod made from a backup of a session. The file is taken when there is no error.
func (m *Manager) PodRestore(id, session, file string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil || !c.Ended.IsZero() {
		return ErrEnded
	}
	if c.Pod == nil || c.Turn != nil || m.busy[id] || m.podState(c).State != devpods.Lost {
		return ErrNotGone
	}
	if err := m.Pods.Restore(c.ID, c.Owner, file, now); err != nil {
		return err
	}
	x := *c
	if x.Session != session { // an older one: what was said since is told from the messages
		x.Session = ""
	}
	x.On, x.Agent, x.Used = PodAgent, PodAgent, []string{PodAgent}
	x.Fresh, x.Asleep, x.Quiet, x.Tries, x.After = false, time.Time{}, now.UTC(), 0, time.Time{}
	return m.save(x)
}

// PodFresh lets a chat whose devpod is gone go on from its messages alone.
func (m *Manager) PodFresh(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil || !c.Ended.IsZero() {
		return ErrEnded
	}
	if c.Pod == nil || c.Turn != nil || m.podState(c).State != devpods.Lost {
		return nil
	}
	x := *c
	x.Pod, x.Session, x.On, x.Tries, x.After = nil, "", "", 0, time.Time{}
	return m.save(x)
}

// PodLive says a chat may have a devpod.
func (m *Manager) PodLive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	return c != nil && c.Ended.IsZero() && (c.Turn != nil || c.waits() || c.Asleep.IsZero())
}

// PodChanged has the chats and those who watch them looked at anew.
func (m *Manager) PodChanged() {
	m.mu.Lock()
	defer m.mu.Unlock()
	close(m.changed)
	m.changed = make(chan struct{})
	m.wake()
}
