package runtime

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
)

// The code of the operator's chat, given for a yes through a fleetd. It is the
// one the operator was shown; what is tried and asked for through a fleetd is
// counted apart from their chat, so that none of it takes anything from them.

const (
	// fleetRounds times wrongCodesMost wrong codes for one approval, ever, are
	// taken through a fleetd; after them it is answered elsewhere alone.
	fleetRounds = 2
	// fleetGuessGroup holds one entry for each of those.
	fleetGuessGroup = "approval-fleet-guesses"
	fleetGuessesFor = approvalShownFor
	// What a fleetd's people may have sent to the operator's chat in an hour,
	// each and in all. One request may take longParts of them.
	fleetSendsEach  = 3
	fleetSendsMost  = 6
	fleetSendsGroup = "approval-fleet-sends"
)

var errFleetClosed = errors.New("too many wrong codes were tried: a yes counts only in the operator's own chat or app now")

// fleetCode takes the code that somebody gave a fleetd for a yes to p, nil when
// it is the one under p in the operator's chat. That is where the code is asked
// for when there is none yet: whoever can read it there was given it by the
// operator, or is them. by is the login of who asks.
func (m *operatorMirror) fleetCode(p store.StoredProposal, code string, by ...string) error {
	if m.db == nil {
		return errors.New("it takes a code, and what was tried cannot be counted here")
	}
	// Held before the code is looked at, so that no crash and no second try at
	// the same moment is one that was not counted.
	release, err := m.fleetGuess(p.ID)
	if err != nil {
		return err
	}
	if code == "" || !approvalCodes.open(p) {
		release()
		return m.askFleetCode(p, strings.Join(by, " "))
	}
	switch approvalCodes.takeAlone(p, code) {
	case codeRight:
		release()
		return nil
	case codeNotHere: // void since a moment ago
		release()
		return errors.New("its code changed just now: ask for it again")
	}
	return errors.New("that is not the code under it in the operator's chat")
}

// fleetGuess counts one more wrong code for an approval; release takes it back.
func (m *operatorMirror) fleetGuess(id string) (release func(), err error) {
	claim := uuid.NewString()
	for i := range fleetRounds * wrongCodesMost {
		key := fmt.Sprint(id, ":", i)
		won, _, err := m.db.KVClaim(fleetGuessGroup, key, fmt.Sprintf(`{"Claim":%q}`, claim), fleetGuessesFor)
		if err != nil {
			return nil, errors.New("it takes a code, and what was tried could not be counted now")
		}
		if won {
			return func() { _, _ = m.db.KVDeleteIf(fleetGuessGroup, key, claim) }, nil
		}
	}
	return nil, errFleetClosed
}

// askFleetCode has p in the operator's chat with a code, and says so. Nothing
// is held for another approval while the message is on its way.
func (m *operatorMirror) askFleetCode(p store.StoredProposal, by string) error {
	const there = "it takes its code: that is under it in the operator's chat"
	if approvalCodes.open(p) {
		return errors.New(there)
	}
	m.fleetMu.Lock()
	if m.fleetAsks[p.ID] {
		m.fleetMu.Unlock()
		return errors.New("it takes its code: that is on its way to the operator's chat")
	}
	if m.fleetAsks == nil {
		m.fleetAsks = map[string]bool{}
	}
	m.fleetAsks[p.ID] = true
	m.fleetMu.Unlock()
	defer func() {
		m.fleetMu.Lock()
		delete(m.fleetAsks, p.ID)
		m.fleetMu.Unlock()
	}()

	from := fleetSends(by)
	err := m.showFrom(from, shownEvent(p), "somebody asked to approve it from the fleet's list, which takes its code. If that is not wanted, answer no")
	switch {
	case errors.Is(err, errNoRoom):
		return m.fleetWait(from)
	case err != nil:
		return errors.New("it takes a code, and that could not be sent to the operator's chat now")
	case onlyInApp(m.db, p) || !approvalCodes.open(p):
		return errors.New("it cannot be shown word for word in the operator's chat, so it has no code: a yes counts only in their app")
	}
	return errors.New(there + " now")
}

// fleetSends is what a message that somebody asked for through a fleetd is
// counted in: their own share, when it is said who they are, and everybody's.
func fleetSends(by string) sendFrom {
	from := sendFrom{shares: []sendShare{{fleetSendsGroup, fleetSendsMost}}, apart: true}
	if by = strings.ToLower(strings.TrimSpace(by)); by != "" {
		from.shares = append(from.shares, sendShare{fleetSendsGroup + ":" + by, fleetSendsEach})
	}
	return from
}

// fleetWait says that no code can be asked for through a fleetd now, and when
// one can again.
func (m *operatorMirror) fleetWait(from sendFrom) error {
	const full = "it takes a code, and the most codes of an hour were asked for from the fleet's list"
	until, err := m.freeAt(1, from)
	if err == nil && until.IsZero() { // there is room, but not for one this long
		until, err = m.freeAt(longParts, from)
	}
	if err != nil || until.IsZero() {
		return errors.New(full + ": try again later")
	}
	minutes := max(1, int((time.Until(until)+time.Minute-1)/time.Minute))
	return fmt.Errorf("%s: the next can be asked for in %d min, at %s UTC. A yes in the operator's own chat or app counts meanwhile", full, minutes, until.UTC().Format("15:04"))
}

// open reports a code for p as it is now that was sent and can still be taken.
func (k *codeKeeper) open(p store.StoredProposal) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.takes(p) != nil
}

// takes is the code of p that open reports. Call it with k.mu held.
func (k *codeKeeper) takes(p store.StoredProposal) *givenCode {
	g := k.by[p.ID]
	if g == nil || !g.stands || g.text != textOf(p) || !g.named.IsZero() || g.wrong >= wrongCodesMost {
		return nil
	}
	return g
}

// takeAlone is take for a code that stands alone, given for p and no other. A
// wrong one is for the caller to count: here it changes nothing.
func (k *codeKeeper) takeAlone(p store.StoredProposal, code string) codeVerdict {
	k.mu.Lock()
	defer k.mu.Unlock()
	g := k.takes(p)
	switch {
	case g == nil:
		return codeNotHere
	case !strings.EqualFold(strings.TrimSpace(code), g.code):
		return codeWrong
	}
	delete(k.by, p.ID)
	return codeRight
}
