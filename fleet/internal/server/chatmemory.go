package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// ChatMemory is agentchat.Memory: KARMAX's, by the right memory.recall.
type ChatMemory struct {
	Admins func(login string) bool // a login has an admin's device
	Groups *Groups
	// Admin says the device a chat was started from is still an admin's, and its owner's.
	Admin func(agentchat.Chat) bool
	Ask   func(ctx context.Context, query string, limit int, who outbound.MemoryAsker) (outbound.PersonNotes, error)
	// KeepOwn and Suggest are DeskMemory's Keep and Suggest.
	KeepOwn keepFunc
	Suggest suggestFunc
}

func (m ChatMemory) Keep(ctx context.Context, c agentchat.Chat, by who.Person, text string, all bool) string {
	is := m.reach(c, by)
	if is.Reach == "" {
		return "It was not kept: " + is.none().Error() + "."
	}
	if !all && is.only() {
		return "It was not kept: " + errOnlyAll.Error() + "."
	}
	return fileMemory(ctx, m.KeepOwn, m.Suggest, by, "chat "+c.ID, all, text)
}

// reach goes by the owner's device for the owner. Of anybody else a message
// keeps the login alone, which gives only what a group gives to that login.
func (m ChatMemory) reach(c agentchat.Chat, by who.Person) memoryReach {
	w, admin := tailnet.Who{Login: by.Login, Shared: true}, false
	if !sameLogin(by.Login, by.Login) {
		return memoryReach{}
	}
	m.Groups.memoryCalm()
	owns := sameLogin(by.Login, c.Owner)
	if owns {
		w = tailnet.Who{Login: c.Owner, StableID: c.Device, Shared: c.Shared}
		admin = c.Admin && m.Admin != nil && m.Admin(c)
	}
	is := m.Groups.ChatReach(m.Groups.Of(w), by.Login, admin, m.Admins, c)
	if owns {
		return is
	}
	if c.Admin && m.Admin != nil && m.Admin(c) {
		return is.readByOne(c.Owner, reachAll, ownerOf)
	}
	return is.readByOne(c.Owner, reachOf(m.Groups.Of(tailnet.Who{Login: c.Owner, StableID: c.Device, Shared: c.Shared}), aboutProfile(c.Profile)), ownerOf)
}

func (m ChatMemory) Reach(c agentchat.Chat, by who.Person) string {
	is := m.reach(c, by)
	if is.Reach == "" {
		return ""
	}
	if is.only() { // the same for everybody
		return fmt.Sprintf("%s %q %v", is.Reach, m.Groups.Boundary, is.None)
	}
	return fmt.Sprintf("%s %s %v %v", strings.ToLower(by.Login), is.Reach, is.Along, is.None)
}

func (m ChatMemory) Notes(ctx context.Context, c agentchat.Chat, by who.Person, text string, asked bool) (string, error) {
	is := m.reach(c, by)
	if is.Reach == "" {
		return "", is.none()
	}
	if is.None {
		if !asked && c.Told == m.Reach(c, by) { // it has been said
			return "", nil
		}
		return noneOf(is) + "\n", nil
	}
	wait, few := memoryWait, memoryFew
	if asked {
		wait, few = memorySearch, 10
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	a, err := m.Groups.asker(by, is)
	if err != nil {
		return "", err
	}
	got, err := m.Ask(ctx, text, few, a)
	if err != nil {
		return "", err
	}
	return foundNotes(memoryNotes(got.Notes, asked), asked, is), nil
}
