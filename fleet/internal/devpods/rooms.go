package devpods

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

var (
	//go:embed scripts/enter.sh
	enterScript string
	//go:embed scripts/leave.sh
	leaveScript string
)

// room is one chat's place in its owner's devpod: a user of its own, whose home
// is /work/<chat>. No other chat's processes can read it, not of the same person
// either, so what was given to one chat alone stays with it.
type room struct {
	chat   string
	user   int    // 0 until it is in the devpod
	ready  bool   // it is laid out
	busy   bool   // it is laid out or cleared now
	over   bool   // it is to be cleared, and then forgotten
	backup string // the file it is made from, if any: it is the manager's
	next   time.Time
	tries  int
}

// Which user is which chat's is said in files that linkUser alone can write.
// devpod-link serve reads them, and so does fleetd after a restart: <user> has
// the chat's id, or nothing when it ended, and <user>.whole is there once the
// home is laid out.
const (
	registerScript = `umask 077; mkdir -p /run/devpod/chats && cd /run/devpod/chats && printf %s "$2" > "$1.part" && mv "$1.part" "$1"`
	wholeScript    = `umask 077; : > "/run/devpod/chats/$1.whole"`
	insideScript   = `cd /run/devpod/chats 2>/dev/null || exit 0
for u in [0-9]*; do
  case $u in *[!0-9]*) continue ;; esac
  w=part; [ ! -e "$u.whole" ] || w=whole
  echo "$u $w $(cat "$u")"
done`
)

var (
	errNoRoom = errors.New("the chat is in no devpod")
	errNotYet = errors.New("the devpods that run are not known yet")
)

// pod is a person's devpod, or their place among those that wait. m.mu is held.
func (m *Manager) pod(login string, now time.Time) *pod {
	k := key(login)
	p := m.pods[k]
	if p == nil {
		p = &pod{owner: k, asked: now, chats: map[string]*room{}}
		m.pods[k] = p
	}
	return p
}

// room is a chat's, with the devpod it is in. m.mu is held.
func (m *Manager) room(chat string) (*pod, *room) {
	for _, p := range m.pods {
		if r := p.chats[chat]; r != nil {
			return p, r
		}
	}
	return nil, nil
}

// as is the command of docker's that runs a script as a chat's user in a devpod.
func as(owner, chat string, user int, script string, args ...string) []string {
	u, home := strconv.Itoa(user), "/work/"+chat
	return append([]string{"exec", "-i", "-u", u + ":" + u, "-e", "HOME=" + home, "-e", "TMPDIR=" + home + "/tmp", "-w", "/work",
		name(owner), "bash", "-c", script, "devpod"}, args...)
}

// argv is as for a chat that is in a devpod.
func (m *Manager) argv(chat, script string, args ...string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, r := m.room(chat)
	switch {
	case r != nil && r.ready && !r.over:
		return as(p.owner, chat, r.user, script, args...), nil
	case !m.adopted:
		return nil, errNotYet
	}
	return nil, errNoRoom
}

// in runs a script as a chat's user.
func (m *Manager) in(ctx context.Context, stdin io.Reader, chat, script string, args ...string) ([]byte, error) {
	argv, err := m.argv(chat, script, args...)
	if err != nil {
		return nil, err
	}
	return m.docker(ctx, stdin, argv...)
}

// rooms begins what is due for the chats of a devpod. m.mu is held.
func (m *Manager) rooms(ctx context.Context, p *pod, dead map[string]bool, now time.Time) {
	for chat, r := range p.chats {
		switch {
		case r.busy:
		case r.user == 0 && dead[chat]:
			m.drop(p, r)
		case p.state != devpods.Running || p.busy || now.Before(r.next):
		case r.over:
			m.doRoom(r, func() { m.clear(ctx, p, r) })
		case !r.ready:
			if p.user >= lastUser {
				m.why[chat] = fmt.Sprintf("your devpod had %d chats, and takes no more: a new one is made when all of them are idle or ended", lastUser-firstUser+1)
				m.drop(p, r)
				continue
			}
			p.user = max(p.user+1, firstUser)
			r.user = p.user
			m.doRoom(r, func() { m.enter(ctx, p, r) })
		}
	}
}

// doRoom runs one thing at a time for a chat's room. m.mu is held.
func (m *Manager) doRoom(r *room, f func()) {
	r.busy = true
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		f()
		m.mu.Lock()
		r.busy = false
		m.mu.Unlock()
		m.Changed()
	}()
}

// drop forgets a chat's room. m.mu is held.
func (m *Manager) drop(p *pod, r *room) {
	if r.backup != "" {
		os.Remove(r.backup)
	}
	if r.user != 0 {
		p.left = r.chat
	}
	if p.chats[r.chat] == r {
		delete(p.chats, r.chat)
	}
}

// enter lays out a chat's room; one that fails is tried again as another user, then given up.
func (m *Manager) enter(ctx context.Context, p *pod, r *room) {
	err := m.layOut(ctx, p.owner, r)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		if lerr := m.leave(ctx, p.owner, r.chat, r.user); lerr != nil && !noPod(lerr) {
			err = errors.Join(err, lerr)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		if r.ready = true; r.backup != "" {
			os.Remove(r.backup)
			r.backup = ""
		}
		delete(m.why, r.chat)
		return
	}
	m.Log("chat %s: its place in the devpod of %s: %v", r.chat, p.owner, err)
	r.user = 0
	r.tries++
	r.next = time.Now().Add(time.Duration(r.tries) * 5 * time.Second)
	if noPod(err) { // sync finds it gone, and the chat has its place in the next one
		return
	}
	if r.tries >= makeTries {
		m.why[r.chat] = "its place in the devpod could not be made"
		m.drop(p, r)
	}
}

func (m *Manager) layOut(ctx context.Context, owner string, r *room) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	// First, for a clone from the backup asks for access already.
	if err := m.link1(ctx, owner, registerScript, strconv.Itoa(r.user), r.chat); err != nil {
		return err
	}
	if _, err := m.docker(ctx, nil, as(owner, r.chat, r.user, enterScript)...); err != nil {
		return err
	}
	if r.backup != "" {
		f, err := os.Open(r.backup)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := m.docker(ctx, f, as(owner, r.chat, r.user, importScript)...); err != nil {
			return fmt.Errorf("its backup could not be laid out: %w", err)
		}
	}
	return m.link1(ctx, owner, wholeScript, strconv.Itoa(r.user))
}

// link1 runs a script as linkUser.
func (m *Manager) link1(ctx context.Context, owner, script string, args ...string) error {
	_, err := m.docker(ctx, nil, append([]string{"exec", "-u", linkUser, name(owner), "sh", "-c", script, "devpod"}, args...)...)
	return err
}

// leave ends all that runs as a chat's user, removes its files, and takes its
// name from the user, whose number is not given again.
func (m *Manager) leave(ctx context.Context, owner, chat string, user int) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := m.docker(ctx, nil, as(owner, chat, user, leaveScript, chat)...); err != nil {
		return err
	}
	return m.link1(ctx, owner, registerScript, strconv.Itoa(user), "")
}

// clear is leave for a room that is over. It is tried again until it is done.
func (m *Manager) clear(ctx context.Context, p *pod, r *room) {
	err := m.leave(ctx, p.owner, r.chat, r.user)
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.ending {
		return // the chat is lost when the devpod is removed
	}
	if err != nil && !noPod(err) {
		m.Log("chat %s: its place in the devpod of %s could not be cleared: %v", r.chat, p.owner, err)
		r.next = time.Now().Add(10 * time.Second)
		return
	}
	m.drop(p, r)
}

// inside are the chats in a devpod that ran before fleetd started; one that ended
// has its user alone. A room that is not whole is cleared: its backup is gone with
// the last fleetd, and its owner's client gives it again.
func (m *Manager) inside(ctx context.Context, owner string) (out []*room, err error) {
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, err := m.docker(lctx, nil, "exec", "-u", linkUser, name(owner), "sh", "-c", insideScript)
	if err != nil {
		return nil, err
	}
	for l := range strings.Lines(string(b)) {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		u, err := strconv.Atoi(f[0])
		if err != nil || u < firstUser {
			return nil, fmt.Errorf("it has a chat of user %q", f[0])
		}
		r := &room{user: u}
		if len(f) == 3 {
			if f[1] == "whole" {
				r.chat, r.ready = f[2], true
			} else if err := m.leave(ctx, owner, f[2], u); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// End takes a chat out of its owner's devpod. The devpod ends with its last chat.
func (m *Manager) End(ctx context.Context, chat string) error {
	m.mu.Lock()
	m.init()
	p, r := m.room(chat)
	switch {
	case r == nil && !m.adopted:
		m.mu.Unlock()
		return errNotYet
	case r == nil || r.over:
		m.mu.Unlock()
		return nil
	case p.busy || r.busy:
		m.mu.Unlock()
		return errors.New("its devpod is being made or changed: later")
	case r.user == 0:
		m.drop(p, r) // step ends the devpod when it was the last
		m.mu.Unlock()
		return nil
	case p.ending: // it goes with its devpod
		r.over = true
		m.mu.Unlock()
		return nil
	case len(p.chats) > 1:
		r.over = true
		p.ending = true
		for _, x := range p.chats {
			p.ending = p.ending && x.over
		}
		if p.ending { // it was the last: step ends the devpod
			m.mu.Unlock()
			return nil
		}
		r.busy = true
		m.mu.Unlock()
		m.clear(context.WithoutCancel(ctx), p, r)
		m.mu.Lock()
		r.busy = false
		m.mu.Unlock()
		return nil // what is not cleared yet is tried again
	}
	p.busy = true
	m.mu.Unlock()
	return m.destroyed(ctx, p)
}

// destroyed is destroy for a devpod that was set busy.
func (m *Manager) destroyed(ctx context.Context, p *pod) error {
	err := m.destroy(ctx, p)
	m.mu.Lock()
	p.busy = false
	m.mu.Unlock()
	return err
}

// Destroy ends a person's devpod with all their chats in it, and says which these were: none when there is no devpod.
func (m *Manager) Destroy(ctx context.Context, login string) (chats []string, err error) {
	m.mu.Lock()
	p := m.pods[key(login)]
	if p == nil || p.state == "" {
		m.mu.Unlock()
		return nil, nil
	}
	if !p.still() {
		m.mu.Unlock()
		return nil, errors.New("this devpod is being made or changed: try again in a moment")
	}
	for chat := range p.chats {
		chats = append(chats, chat)
	}
	p.busy = true
	m.mu.Unlock()
	slices.Sort(chats)
	return chats, m.destroyed(ctx, p)
}
