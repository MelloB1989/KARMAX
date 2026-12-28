package desk

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Who wrote or answered in the sessions of an OS user. What Claude Code began
// for somebody there can run on when their right is gone or the session ended,
// and read the files of the user's other sessions: so they are remembered, as
// Owners are.

// cleared is one clearing of an OS user: who did it, and when.
type cleared struct {
	User string    `json:"user"`
	By   string    `json:"by"`
	At   time.Time `json:"at"`
}

func (s *state) isCleared(user string) bool {
	return slices.ContainsFunc(s.Cleared, func(c cleared) bool { return c.User == user })
}

// isNew says whether this is a desk's first start: desk.json is not there, nor
// anything that an earlier one leaves.
func (m *Manager) isNew() bool {
	for _, p := range []string{m.State + ".bad", m.sentFile()} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

// Writes notes on disk that a login is about to write or answer in a session,
// "" for somebody at the host. When it cannot be written, Writers says so.
func (m *Manager) Writes(session, login string) {
	login = strings.ToLower(login)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	i := m.find(session)
	if i < 0 {
		return
	}
	u := m.st.Sessions[i].User
	if slices.Contains(m.st.Writers[u], login) {
		return
	}
	if m.st.Writers == nil {
		m.st.Writers = map[string][]string{}
	}
	m.st.Writers[u] = append(m.st.Writers[u], login)
	m.save()
}

// Writers are the logins that ever wrote or answered in a session as an OS
// user. known is false when there may be others: from before they were noted,
// or because desk.json cannot be read or written.
func (m *Manager) Writers(user string) (logins []string, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	if m.unsaved {
		m.save()
	}
	return slices.Clone(m.st.Writers[user]), !m.unsaved && (m.st.Noted || m.st.isCleared(user))
}

// osUser is an OS user as the record has it, "" for fleetd's own, and own is the name of that one.
func osUser(name string) (u, own string) {
	if me, err := user.Current(); err == nil {
		own = me.Username
	}
	if name == own {
		return "", own
	}
	return name, own
}

// WritersOf is what is known of the writers of each OS user that has or had a
// session. With a name it is that one's alone, with the programs that run as it.
func (m *Manager) WritersOf(ctx context.Context, name string) ([]fleetapi.DeskWriters, error) {
	u, own := osUser(name)
	if name != "" {
		if _, err := user.Lookup(name); err != nil {
			return nil, invalidf("no OS user %q on this machine", name)
		}
	}
	m.mu.Lock()
	m.loadAll()
	users := []string{u}
	if name == "" {
		users = nil
		for _, r := range m.st.Sessions {
			users = append(users, r.User)
		}
		for u := range m.st.Owners {
			users = append(users, u)
		}
		for u := range m.st.Writers {
			users = append(users, u)
		}
		for _, c := range m.st.Cleared {
			users = append(users, c.User)
		}
		slices.Sort(users)
		users = slices.Compact(users)
	}
	out := []fleetapi.DeskWriters{}
	for _, u := range users {
		w := fleetapi.DeskWriters{User: u, Writers: slices.Clone(m.st.Writers[u]), Owners: slices.Clone(m.st.Owners[u]),
			Known: !m.unsaved && (m.st.Noted || m.st.isCleared(u))}
		if u == "" {
			w.User = own
		}
		for _, r := range m.st.Sessions {
			if r.User == u {
				w.Sessions = append(w.Sessions, r.Name)
			}
		}
		for _, c := range m.st.Cleared {
			if c.User == u {
				w.Cleared = append(w.Cleared, fleetapi.DeskCleared{By: c.By, At: c.At})
			}
		}
		out = append(out, w)
	}
	m.mu.Unlock()
	if name != "" {
		var err error
		if out[0].Programs, err = programsOf(ctx, name); err != nil {
			out[0].Unseen = err.Error()
		}
	}
	return out, nil
}

// programsOf are the programs that run as an OS user, each with its pid and its
// name alone: a command line can have a secret in it.
func programsOf(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ps", "-U", name, "-o", "pid=,comm=").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 { // none
		err = nil
	}
	var all []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			all = append(all, l)
		}
	}
	return all, err
}

// ClearWriters forgets who had a session or wrote in one as an OS user: by, an
// admin, says that nothing of theirs is left there. Who still has a session
// there stays.
func (m *Manager) ClearWriters(name, by string) error {
	if _, err := user.Lookup(name); err != nil {
		return invalidf("no OS user %q on this machine", name)
	}
	u, _ := osUser(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	owners, writers, before := m.st.Owners[u], m.st.Writers[u], m.st.Cleared
	delete(m.st.Owners, u)
	delete(m.st.Writers, u)
	m.st.Cleared = append(slices.Clone(before), cleared{User: u, By: by, At: m.Now().UTC()})
	for _, r := range m.st.Sessions {
		if r.User == u {
			m.st.owned(r)
		}
	}
	if err := m.write(); err != nil {
		if owners != nil {
			m.st.Owners[u] = owners
		}
		if writers != nil {
			m.st.Writers[u] = writers
		}
		m.st.Cleared = before
		return err
	}
	m.logf("%s cleared who wrote in the sessions of OS user %s", by, name)
	return nil
}
