package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/store"
)

// fleetRounds is how many codes of one approval may be voided by wrong ones
// through a fleetd before it is answered in the operator's own chat alone.
const fleetRounds = 2

// fleetCode takes the code that somebody gave a fleetd for a yes to p, nil when
// it is the one under p in the operator's chat. That is where the code is asked
// for when there is none yet: whoever can read it there was given it by the
// operator, or is them.
func (m *operatorMirror) fleetCode(p store.StoredProposal, code string) error {
	m.fleetMu.Lock()
	defer m.fleetMu.Unlock()
	if m.fleetVoid[p.ID] >= fleetRounds {
		return errors.New("too many wrong codes were tried: a yes counts only in the operator's own chat or app now")
	}
	if code == "" || !approvalCodes.open(p) {
		return m.askFleetCode(p, "somebody asked to approve it from the fleet's list, which takes its code. If that is not wanted, answer no")
	}
	switch approvalCodes.takeAlone(p, code) {
	case codeRight:
		return nil
	case codeVoid:
		if m.fleetVoid == nil {
			m.fleetVoid = map[string]int{}
		}
		if m.fleetVoid[p.ID]++; m.fleetVoid[p.ID] >= fleetRounds {
			return errors.New("that is not its code, and too many were tried: a yes counts only in the operator's own chat or app now")
		}
		return m.askFleetCode(p, fmt.Sprintf("%d wrong codes were tried from the fleet's list, so this is a new one", wrongCodesMost))
	}
	return errors.New("that is not the code under it in the operator's chat")
}

// askFleetCode has p in the operator's chat with a code, and says so.
func (m *operatorMirror) askFleetCode(p store.StoredProposal, why string) error {
	const there = "it takes its code: that is under it in the operator's chat"
	if approvalCodes.open(p) {
		return errors.New(there)
	}
	m.asking.Lock()
	defer m.asking.Unlock()
	if !m.showApproval(shownEvent(p), why) {
		approvalCodes.void(p.ID) // nobody has seen it
		return errors.New("it takes a code, and that could not be sent to the operator's chat now")
	}
	if onlyInApp(m.db, p) || !approvalCodes.open(p) {
		return errors.New("it cannot be shown word for word in the operator's chat, so it has no code: a yes counts only in their app")
	}
	return errors.New(there + " now")
}

// open reports a code for p as it is now that can still be taken.
func (k *codeKeeper) open(p store.StoredProposal) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	g := k.by[p.ID]
	return g != nil && g.text == textOf(p) && g.named.IsZero() && g.wrong < wrongCodesMost
}

// takeAlone is take for a code that stands alone, given for p and no other: a
// wrong one counts against p. codeVoid is the wrong one that was one too many.
func (k *codeKeeper) takeAlone(p store.StoredProposal, code string) codeVerdict {
	k.mu.Lock()
	defer k.mu.Unlock()
	g := k.by[p.ID]
	if g == nil || g.text != textOf(p) || !g.named.IsZero() || g.wrong >= wrongCodesMost {
		return codeNotHere
	}
	if strings.EqualFold(strings.TrimSpace(code), g.code) {
		delete(k.by, p.ID)
		return codeRight
	}
	if g.wrong++; g.wrong >= wrongCodesMost {
		return codeVoid
	}
	return codeWrong
}
