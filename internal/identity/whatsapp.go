package identity

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// WhatsApp addresses one account in two ways: by its number, and by an
// internal id ("...@lid"). Which of them a message arrives under is WhatsApp's
// choice and can change, so knowing the operator by the number alone may lock
// them out. The pair is learned only from the channel itself: a proven direct
// message that names the chat one way and its only other party the other way.

// AliasGroup is the store group of internal ids learned as the operator's: id
// to the number it goes with. No expiry: an account keeps its ids.
const AliasGroup = "identity-operator-aliases"

// seenGroup holds the operator's numbers a proven message arrived under.
const seenGroup = "identity-operator-seen"

const (
	numberServer = "@s.whatsapp.net"
	lidServer    = "@lid"
)

func isLID(id string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(id)), lidServer)
}

func isNumber(id string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(id)), numberServer)
}

// NoteWhatsApp learns from a proven direct message how WhatsApp addresses the
// operator. The caller vouches that the message is direct, and proven.
func (p *People) NoteWhatsApp(chat, sender string) error {
	if p == nil || p.dir.RoleOf(sender) == RoleLinked {
		return nil // KARMAX's own account
	}
	number, lid := "", ""
	for _, id := range []string{chat, sender} {
		switch {
		case isNumber(id):
			number = id
		case isLID(id):
			lid = shown(id)
		}
	}
	if number == "" || !p.IsOperator(Sender{Channel: chWhatsApp, ID: number}) {
		return nil
	}
	if lid != "" {
		if err := p.remember(AliasGroup, lid, Bare(number)); err != nil {
			return err
		}
	}
	if isNumber(sender) {
		return p.remember(seenGroup, Bare(number), "1")
	}
	return nil
}

func (p *People) remember(group, key, value string) error {
	if had, ok, err := p.store.KVGet(group, key); err != nil || ok && had == value {
		return err
	}
	return p.store.KVSet(group, key, value, 0)
}

// OperatorHandles are the operator's own ids: the configured WhatsApp accounts
// and what was linked to whoever has the role.
func (p *People) OperatorHandles() ([]store.PersonHandle, error) {
	if p == nil {
		return nil, nil
	}
	var out []store.PersonHandle
	for _, a := range p.dir.ownAccounts() {
		out = append(out, store.PersonHandle{Channel: chWhatsApp, ID: a})
	}
	all, err := p.store.ListPeople()
	if err != nil {
		return nil, err
	}
	for _, person := range all {
		if person.Role != string(RoleOperator) || person.Gone(time.Now()) {
			continue
		}
		hs, err := p.store.PersonHandles(person.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, hs...)
	}
	return out, nil
}

// WhatsAppIDs says how the operator is known on WhatsApp: the numbers, whether
// an internal id of theirs is known too, and whether a message was ever proven
// to arrive under one of the numbers.
func (p *People) WhatsAppIDs() (numbers []string, lid, seen bool, err error) {
	hs, err := p.OperatorHandles()
	if err != nil {
		return nil, false, false, err
	}
	for _, h := range hs {
		switch {
		case h.Channel != chWhatsApp:
		case isLID(h.ID):
			lid = true
		case !slices.Contains(numbers, h.ID):
			numbers = append(numbers, h.ID)
		}
	}
	if len(numbers) == 0 {
		return nil, lid, false, nil
	}
	learned, err := p.store.KVList(AliasGroup)
	if err != nil {
		return nil, false, false, err
	}
	for _, e := range learned {
		lid = lid || slices.Contains(numbers, e.Value)
	}
	for _, n := range numbers {
		_, ok, err := p.store.KVGet(seenGroup, n)
		if err != nil {
			return nil, false, false, err
		}
		seen = seen || ok
	}
	return numbers, lid, seen, nil
}

// CheckWhatsApp is why `on` can't start on an install with WhatsApp: the
// operator is known there by a number alone, and nothing shows that their
// messages arrive under it.
func (p *People) CheckWhatsApp() error {
	numbers, lid, seen, err := p.WhatsAppIDs()
	if err != nil {
		return fmt.Errorf("people: %w", err)
	}
	if len(numbers) == 0 || lid || seen {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrNoWhatsAppID, strings.Join(numbers, ", "))
}
