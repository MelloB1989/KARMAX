package runtime

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/comms"
)

// ruleSim runs one operator chat through raises of every kind, answers, time
// passing, outages, sends that fail, sends that time out but arrive,
// decisions made while a message is on its way, and restarts. It keeps what
// the operator saw of each approval by the clock of the store, which the
// mirror shares.
type ruleSim struct {
	*chatOf
	rnd   *rand.Rand
	shift time.Duration // how far the store's clock was moved on
	n     int           // approvals raised
	kinds map[string]string
	// named is when an approval was last named in a message; whole when it
	// was last shown whole, listed when it was last on a list.
	named, whole, listed map[string]time.Time
	decided              map[string]time.Time
	wholes               map[string][]time.Time // every time each was shown whole
	arrived              []time.Time            // every message that reached the chat
	restartAt            time.Time
	// trouble is the last time the chat came back, KARMAX started, an
	// approval was raised or a send failed; looks counts the looks since.
	trouble time.Time
	looks   int
	log     []string
}

var ruleTitle = regexp.MustCompile(`Delete (r\d{3})`)

// ruleKinds are the kinds raised: those asked in the chat, and others.
var ruleKinds = []string{"", "task", "message", api.WorkProposal, api.HowtoProposal, "role:finance", "a.kind.not.named"}

func (s *ruleSim) now() time.Time { return time.Now().Add(s.shift) }

// later moves the store's clock, and the mirror's with it, on by d.
func (s *ruleSim) later(d time.Duration) {
	s.laterBy(d)
	s.shift += d
}

func (s *ruleSim) troubled(why string) {
	s.trouble, s.looks = s.now(), 0
	s.log = append(s.log, why)
}

// post is the chat: down, failing now and then, timing out now and then
// after the message arrived, and now and then the operator decides another
// approval while the message is on its way.
func (s *ruleSim) post(_, text string) (string, error) {
	if s.rnd.IntN(10) == 0 {
		inIt := map[string]bool{}
		for _, m := range ruleTitle.FindAllStringSubmatch(text, -1) {
			inIt[m[1]] = true
		}
		open, _ := s.db.ListProposals("pending", 1000)
		for _, p := range open {
			if !inIt[p.ID] {
				if won, err := s.db.DecideProposalIfPending(p.ID, "approved", "", "operator"); err == nil && won {
					s.decided[p.ID] = s.now()
					s.log = append(s.log, "decided while sending "+p.ID)
				}
				break
			}
		}
	}
	if s.down || s.rnd.IntN(20) == 0 {
		s.troubled("a send failed")
		return "", errors.New("no way there")
	}
	s.sent = append(s.sent, text)
	s.readSent(text)
	if s.rnd.IntN(8) == 0 {
		s.log = append(s.log, "a send timed out after it arrived")
		return "", fmt.Errorf("timed out: %w", comms.ErrUnknownOutcome)
	}
	return fmt.Sprint("id", len(s.sent)-1), nil
}

// readSent takes in a message that reached the chat, and checks the bounds:
// no more than mostAnHour in an hour, each approval whole at most once a day,
// nothing decided before and no kind not asked in the chat.
func (s *ruleSim) readSent(text string) {
	now := s.now()
	s.arrived = append(s.arrived, now)
	n := 0
	for _, at := range s.arrived {
		if now.Sub(at) < time.Hour {
			n++
		}
	}
	if n > mostAnHour {
		s.Fatalf("%d messages within an hour; steps %q; sent %q", n, s.log, s.sent)
	}
	list := strings.Contains(text, "approvals wait for your answer")
	for _, m := range ruleTitle.FindAllStringSubmatch(text, -1) {
		id := m[1]
		if _, ok := s.decided[id]; ok {
			s.Fatalf("%s was named after it was decided; steps %q; sent %q", id, s.log, s.sent)
		}
		if !askedInChat[s.kinds[id]] {
			s.Fatalf("%s of kind %q reached the chat; steps %q; sent %q", id, s.kinds[id], s.log, s.sent)
		}
		s.named[id] = now
		if list {
			s.listed[id] = now
			continue
		}
		s.whole[id] = now
		for _, at := range s.wholes[id] {
			if now.Sub(at) < askedOnce {
				s.Fatalf("%s shown whole twice within a day; steps %q; sent %q", id, s.log, s.sent)
			}
		}
		s.wholes[id] = append(s.wholes[id], now)
	}
}

func (s *ruleSim) look() {
	s.later(20 * time.Second) // the looks are nextWaitingEvery apart
	s.m.showWaiting()
	s.looks++
}

func (s *ruleSim) restart() {
	approvalCodes.forget()
	m := newOperatorMirror(zap.NewNop(), func(text string) error { _, err := s.post("", text); return err }, nil, s.m.policy)
	m.db, m.post, m.now = s.db, s.post, s.now
	s.m = m
	s.restartAt = s.now()
	s.troubled("restart")
}

func (s *ruleSim) step() {
	switch k := s.rnd.IntN(10); {
	case k < 3: // raise
		id := fmt.Sprintf("r%03d", s.n)
		s.n++
		p := s.pending(id, "pay 5", 0)
		p.Kind = ruleKinds[s.rnd.IntN(len(ruleKinds))]
		s.kinds[id] = p.Kind
		if _, err := s.db.DB().Exec("UPDATE proposals SET kind = ? WHERE id = ?", p.Kind, id); err != nil {
			s.Fatal(err)
		}
		s.troubled(fmt.Sprintf("raise %s %q", id, p.Kind))
		if askedInChat[p.Kind] { // the others are raised without the chat
			s.m.handle(shownEvent(p))
		}
	case k < 5: // answer one the operator saw whole, or one in the app
		open, _ := s.db.ListProposals("pending", 1000)
		if len(open) == 0 {
			return
		}
		p := open[s.rnd.IntN(len(open))]
		if _, seen := s.whole[p.ID]; !seen && s.rnd.IntN(3) > 0 {
			return
		}
		if won, err := s.db.DecideProposalIfPending(p.ID, "approved", "", "operator"); err != nil || !won {
			s.Fatal(won, err)
		}
		s.decided[p.ID] = s.now()
		s.log = append(s.log, "answer "+p.ID)
	case k == 5: // time passes
		d := time.Duration(1+s.rnd.IntN(30)) * time.Hour
		s.later(d)
		s.log = append(s.log, fmt.Sprint("later ", d))
	case k == 6: // an outage starts or ends
		s.down = !s.down
		s.troubled(fmt.Sprint("down ", s.down))
	case k == 7:
		s.restart()
	default:
		s.log = append(s.log, "look")
	}
	s.look()
}

// check is the rule: once the chat has worked for longer than the longest
// wait after a failed send and an hour's messages (chatWaitsMax), and three
// looks went by, every recent question asked in the chat was shown to the
// operator since it was raised, and again since the last start when the
// codes it was shown with died more than a day ago; and while one named on a
// list waits, one of the list is shown whole, so the list goes on.
func (s *ruleSim) check() {
	if s.down || s.looks < 3 || s.now().Sub(s.trouble) <= chatWaitsMax {
		return
	}
	open, err := s.db.ListProposals("pending", 1000)
	if err != nil {
		s.Fatal(err)
	}
	listedWaits, goesOn := "", false
	for _, p := range open {
		if !askedRecently(p) || !askedInChat[p.Kind] {
			continue
		}
		at, ok := s.named[p.ID]
		switch {
		case !ok:
			s.Fatalf("%s was never shown; steps %q; sent %q", p.ID, s.log, s.sent)
		// A minute's grace: the store keeps when a mark ends to the second.
		case at.Before(s.restartAt) && s.now().Sub(at) > askedOnce+time.Minute:
			s.Fatalf("%s was not shown since the start; steps %q; sent %q", p.ID, s.log, s.sent)
		}
		if l, ok := s.listed[p.ID]; ok {
			listedWaits = p.ID
			if w, ok := s.whole[p.ID]; ok && !w.Before(l) {
				goesOn = true
			}
		}
	}
	if listedWaits != "" && !goesOn {
		s.Fatalf("%s waits on a list that does not go on; steps %q; sent %q", listedWaits, s.log, s.sent)
	}
}

// Every recent question is shown to the operator once the chat works,
// whatever else waits, in any order of raise, answer, expiry, outage, failed
// or timed out send, decision on the way and restart; and never more than
// once a day each, or mostAnHour messages in an hour in all.
func TestEveryRecentQuestionIsShownOnceTheChatWorks(t *testing.T) {
	for seed := range uint64(300) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			s := &ruleSim{chatOf: newChat(t), rnd: rand.New(rand.NewPCG(seed, 7)), kinds: map[string]string{},
				named: map[string]time.Time{}, whole: map[string]time.Time{}, listed: map[string]time.Time{},
				decided: map[string]time.Time{}, wholes: map[string][]time.Time{}}
			s.restart()
			for range 80 {
				s.step()
				s.check()
			}
		})
	}
}
