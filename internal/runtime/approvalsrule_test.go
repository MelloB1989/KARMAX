package runtime

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// ruleSim runs one operator chat through raises, answers, time passing,
// outages and restarts, and keeps what the operator saw of each approval by
// the clock of the store.
type ruleSim struct {
	*chatOf
	rnd   *rand.Rand
	shift time.Duration // how far the store's clock was moved on
	n     int           // approvals raised
	read  int           // c.sent read so far
	// named is when an approval was last named in a message; whole when it
	// was last shown whole, listed when it was last on a list.
	named, whole, listed map[string]time.Time
	restartAt            time.Time
	// upFor is how many looks the chat has been up since it came back, the
	// process started or an approval was raised.
	upFor int
	log   []string
}

var ruleTitle = regexp.MustCompile(`Delete (r\d{3})`)

func (s *ruleSim) now() time.Time { return time.Now().Add(s.shift) }

// read takes in what was sent since the last read.
func (s *ruleSim) readSent() {
	for ; s.read < len(s.sent); s.read++ {
		text := s.sent[s.read]
		list := strings.Contains(text, "approvals wait for your answer")
		for _, m := range ruleTitle.FindAllStringSubmatch(text, -1) {
			s.named[m[1]] = s.now()
			if list {
				s.listed[m[1]] = s.now()
			} else {
				s.whole[m[1]] = s.now()
			}
		}
	}
}

func (s *ruleSim) look() {
	s.m.showWaiting()
	s.readSent()
	if !s.down {
		s.upFor++
	}
}

func (s *ruleSim) step() {
	switch k := s.rnd.IntN(10); {
	case k < 3: // raise
		id := fmt.Sprintf("r%03d", s.n)
		s.n++
		p := s.pending(id, "pay 5", 0)
		s.m.handle(shownEvent(p))
		s.upFor = 0
		s.log = append(s.log, "raise "+id)
	case k < 5: // answer one the operator saw whole, or one in the app
		open, _ := s.db.ListProposals("pending", 1000)
		if len(open) == 0 {
			return
		}
		p := open[s.rnd.IntN(len(open))]
		if _, seen := s.whole[p.ID]; !seen && s.rnd.IntN(3) > 0 {
			return
		}
		if _, err := s.db.DecideProposalIfPending(p.ID, "approved", "", "operator"); err != nil {
			s.Fatal(err)
		}
		s.log = append(s.log, "answer "+p.ID)
	case k == 5: // time passes
		d := time.Duration(1+s.rnd.IntN(30)) * time.Hour
		s.laterBy(d)
		s.shift += d
		s.log = append(s.log, fmt.Sprint("later ", d))
	case k == 6: // an outage starts or ends
		s.down = !s.down
		s.upFor = 0
		s.log = append(s.log, fmt.Sprint("down ", s.down))
	case k == 7: // a restart
		approvalCodes.forget()
		m := newOperatorMirror(zap.NewNop(), s.m.send, nil, s.m.policy)
		m.db, m.post = s.db, s.m.post
		s.m = m
		s.restartAt = s.now()
		s.upFor = 0
		s.log = append(s.log, "restart")
	default:
		s.log = append(s.log, "look")
	}
	s.look()
}

// check is the rule: once the chat has worked for a minute (three looks),
// every recent question was shown to the operator since it was raised, and
// again since the last start when the codes it was shown with died more than a
// day ago; and while one named on a list waits, one of the list is shown
// whole, so the list goes on.
func (s *ruleSim) check() {
	if s.down || s.upFor < 3 {
		return
	}
	open, err := s.db.ListProposals("pending", 1000)
	if err != nil {
		s.Fatal(err)
	}
	listedWaits, goesOn := "", false
	for _, p := range open {
		if !askedRecently(p) {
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

// Every recent question is shown to the operator within a minute of the chat
// working, whatever else waits, in any order of raise, answer, expiry, outage
// and restart.
func TestEveryRecentQuestionIsShownWithinAMinuteOfTheChatWorking(t *testing.T) {
	for seed := range uint64(300) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			s := &ruleSim{chatOf: newChat(t), rnd: rand.New(rand.NewPCG(seed, 7)),
				named: map[string]time.Time{}, whole: map[string]time.Time{}, listed: map[string]time.Time{}}
			for range 60 {
				s.step()
				s.check()
			}
		})
	}
}
