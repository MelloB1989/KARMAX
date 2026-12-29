package devpods

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// Own is what is known of a person's own Claude token (docs/CLAUDE-TOKENS.md).
type Own int

const (
	OwnNone    Own = iota // there is none: a devpod that has it is ended
	OwnUnknown            // it cannot be said now: nothing changes
	OwnNo                 // there is one that is not to be used: refused, or past its end
	OwnYes
)

const (
	ownPrefix = "person:"
	// ownMark follows the account of a devpod that had its person's own token before: a turn may still run on it.
	ownMark = "\nafter their own"
)

// OwnAccount is the account name of a person's own token.
func OwnAccount(login string) string { return ownPrefix + key(login) }

// OwnerOf is the person whose own token an account is, "" for one of the fleet's.
func OwnerOf(account string) string {
	login, ok := strings.CutPrefix(account, ownPrefix)
	if !ok {
		return ""
	}
	return login
}

// owns asks for every devpod's person, without the lock: who answers reads the ledger.
func (m *Manager) owns() map[string]Own {
	if m.Own == nil {
		return nil
	}
	m.mu.Lock()
	owners := make([]string, 0, len(m.pods))
	for owner := range m.pods {
		owners = append(owners, owner)
	}
	m.mu.Unlock()
	out := map[string]Own{}
	for _, owner := range owners {
		out[owner] = m.Own(owner)
	}
	return out
}

// ownFor is the person's own account for a devpod that waits for one, "" when it gets one of the fleet's. m.mu is held.
func (m *Manager) ownFor(p *pod, own map[string]Own, now time.Time) string {
	if a := OwnAccount(p.owner); own[p.owner] == OwnYes && !p.noOwn && !m.limited[a].After(now) {
		return a
	}
	return ""
}

// mind ends a devpod that has a token which is there no more, and gives
// another login to one whose token is not to be used or was replaced. m.mu is held.
func (m *Manager) mind(ctx context.Context, p *pod, own map[string]Own, now time.Time) {
	is, asked := own[p.owner]
	if !asked || p.state != devpods.Running || !p.still() {
		return
	}
	switch {
	case is == OwnNone && p.hasOwn:
		if !now.Before(p.next) {
			p.next = now.Add(syncEvery) // when its machine does not answer
			m.Log("devpod of %s: their token is there no more: it is ended", p.owner)
			m.do(p, func() { _ = m.destroy(ctx, p) })
		}
	case p.renew && is == OwnYes, is == OwnNo && OwnerOf(p.account) != "":
		p.renew = false
		p.account, p.asked = "", now
	}
}

// Renew has a person's devpod go on with the token they have now, from its next turn.
func (m *Manager) Renew(login string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.limited, OwnAccount(login))
	if p := m.pods[key(login)]; p != nil {
		p.renew, p.noOwn = true, false
	}
}

// EndOwn ends the devpod that has a person's own token. One that is being made
// or changed now, or whose machine is away, is ended by mind as soon as that can be.
func (m *Manager) EndOwn(ctx context.Context, login string) (chats []string, err error) {
	m.mu.Lock()
	p := m.pods[key(login)]
	holds := p != nil && p.hasOwn
	m.mu.Unlock()
	if !holds {
		return nil, nil
	}
	return m.Destroy(ctx, login)
}

// errOwn is a token of a person's own that could not be given.
var errOwn = errors.New("the person's own token could not be opened")

// Owners are the people with a turn in a devpod since a moment, or with one that is being made.
func (m *Manager) Owners(since time.Time) (out []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner, p := range m.pods {
		if p.state != devpods.Running || !p.still() || p.last.After(since) || p.seen.After(since) {
			out = append(out, owner)
		}
	}
	slices.Sort(out)
	return out
}

// looked notes that a chat has a turn now, and doubts a person's own token when that turn failed.
func (m *Manager) looked(chat string, failed bool, now time.Time) {
	m.mu.Lock()
	login := ""
	if p, _ := m.room(chat); p != nil {
		p.seen = now
		login = OwnerOf(p.account)
	}
	m.mu.Unlock()
	if failed && login != "" && m.Doubt != nil {
		m.Doubt(login)
	}
}
