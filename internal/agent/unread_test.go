package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// unreadStore is a lane store whose records of sends can be made unreadable.
type unreadStore struct {
	laneStore
	own, others atomic.Bool
}

var errUnread = errors.New("database disk image is malformed")

func (s *unreadStore) TurnSends(id string) ([]store.TurnSend, error) {
	if s.own.Load() {
		return nil, errUnread
	}
	return s.laneStore.TurnSends(id)
}

func (s *unreadStore) OtherSends(id string, since time.Time) ([]store.TurnSend, error) {
	if s.others.Load() {
		return nil, errUnread
	}
	return s.laneStore.OtherSends(id, since)
}

func (s *unreadStore) OtherSendsTried(id string, since time.Time) ([]store.TurnSend, error) {
	if s.others.Load() {
		return nil, errUnread
	}
	return s.laneStore.OtherSendsTried(id, since)
}

// spoil puts a row no reader can take into a chat's history. An outbound one
// makes the list of recent sends unreadable too.
func (r *laneRig) spoil(chat, direction string) {
	if _, err := r.st.DB().Exec(`INSERT INTO channel_messages (id, channel_id, channel_type, direction, content, reply_to_id, created_at)
VALUES (?, ?, 'whatsapp', ?, 'x', NULL, datetime('now', '+1 hour'))`, "spoilt-"+chat+direction, chat, direction); err != nil {
		r.t.Error(err)
	}
}

func (r *laneRig) unspoil() {
	if _, err := r.st.DB().Exec(`DELETE FROM channel_messages WHERE id LIKE 'spoilt-%'`); err != nil {
		r.t.Error(err)
	}
}

// Every read of what was sent fails in turn, at the start of a turn or once its
// model is at work. The turn before had answered in the same chat a moment ago.
// The turn does not panic, its answer goes out, and when it fails after a send
// nobody is told that nothing was sent.
func TestATurnOutlivesEveryUnreadableRecordOfSends(t *testing.T) {
	type rig struct {
		*laneRig
		st *unreadStore
	}
	recent := func(r rig) { r.spoil("another-chat", "outbound") }
	history := func(r rig) { r.spoil(operatorChat, "inbound") }
	both := func(r rig) { recent(r); history(r) }
	own := func(r rig) { r.st.own.Store(true) }
	others := func(r rig) { r.st.others.Store(true) }
	readable := func(r rig) { r.unspoil(); r.st.own.Store(false); r.st.others.Store(false) }
	for name, c := range map[string]struct {
		start, during func(rig)
		lanes         bool // only lanes read it
	}{
		"nothing":                       {},
		"recent sends at the start":     {start: recent, during: readable},
		"the chat at the start":         {start: history, during: readable},
		"both at the start":             {start: both, during: readable},
		"recent sends after the model":  {during: recent},
		"the chat after the model":      {during: history},
		"recent sends, all along":       {start: recent},
		"everything, all along":         {start: func(r rig) { both(r); own(r); others(r) }},
		"its own sends, all along":      {start: own, lanes: true},
		"others' sends, all along":      {start: others, lanes: true},
		"its own sends after the model": {during: own, lanes: true},
		"others' sends after the model": {during: others, lanes: true},
	} {
		for _, lanes := range []string{"0s", ""} {
			for _, fails := range []bool{false, true} {
				if c.lanes && lanes == "" {
					continue
				}
				t.Run(fmt.Sprintf("%s, lanes %v, fails %v", name, lanes != "", fails), func(t *testing.T) {
					var h heard
					r := rig{st: &unreadStore{}}
					r.laneRig = laneAgent(t, lanes, func(a *Agent) {
						h.listen(a)
						r.st.laneStore = a.store
						a.laneDeps.store = r.st
					})
					r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
						if p == laneProbePrompt {
							return "OK", nil, nil
						}
						if c.during != nil {
							c.during(r)
						}
						if fails {
							_ = r.a.commsSend("wa", "a-client", quoteSent)
							return "", nil, errors.New("all models failed")
						}
						return "It is a quarter past nine.", nil, nil
					}}))
					r.failOn("operator question")
					if into := time.Duration(time.Now().Nanosecond()); into > 600*time.Millisecond {
						time.Sleep(time.Second - into) // the record is kept to the second, and the two belong in one
					}
					r.shellSend(operatorChat, "The answer to the question before.")
					if c.start != nil {
						c.start(r)
					}
					e := says(operatorChat, "operator question about the roof")
					r.send(e)
					want := store.TurnOK
					if fails {
						want = store.TurnFailed
					}
					eventually(t, "the turn is closed", func() bool {
						s := r.statuses([]bus.Event{e})
						return s[store.TurnOK]+s[store.TurnFailed] == 1
					})
					row, _, err := r.laneRig.st.AgentTurnByEvent(e.ID)
					if err != nil || row.Status != want || strings.Contains(row.Error, "panic") {
						t.Fatalf("closed as %q of %q (%v), want %q", row.Status, row.Error, err, want)
					}
					if !fails {
						eventually(t, "its answer is in the chat", func() bool {
							return strings.Contains(strings.Join(r.chats.all(), "\n"), "It is a quarter past nine.")
						})
						return
					}
					eventually(t, "the failure is told of", func() bool { return len(toldOf(&h, "all models failed")) > 0 })
					if got := toldOf(&h, safeAgain); len(got) > 0 {
						t.Errorf("the quote went out, and it says %q", got)
					}
				})
			}
		}
	}
}

// The same reads for a turn a stop cut off: with no telling whether its chat
// was written to, it is not run again, and a task that goes on is told so.
func TestACutTurnWithAnUnreadableChatMayHaveSpoken(t *testing.T) {
	r := laneAgent(t, "", nil)
	run, stop := context.WithCancel(context.Background())
	stop()
	w := &turnWork{run: run, evt: says(operatorChat, "one"), started: time.Now()}
	w.modelAsked()
	if r.a.cutAfterActing(w, nil, errors.New("cut")) {
		t.Fatal("nothing happened, and it counts as having acted")
	}
	r.spoil(operatorChat, "inbound")
	if !r.a.cutAfterActing(w, nil, errors.New("cut")) {
		t.Error("nobody can say whether it spoke in the chat, and it would be run again")
	}
}

// The next turn takes the session in the second a send comes, and could not
// read what was on record then: the send may be either's. It is no answer to
// the first one's question, and both of them may tell of it.
func TestASendBesideAnUnreadableStartIsLeftToNobody(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	began := time.Now().Truncate(time.Second)
	first, next := &turnBatch{id: "first"}, &turnBatch{id: "next"}
	l.tookSession(first, began, r.a.sentInSecond(began))
	r.spoil("another-chat", "outbound")
	unread := r.a.sentInSecond(began)
	r.unspoil()
	l.tookSession(next, began, unread)
	if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "a-shells", ChannelID: "ana", ChannelType: "whatsapp",
		Direction: "outbound", Content: quoteSent, CreatedAt: began}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []*turnBatch{first, next} {
		if r.a.answeredSince(b, "ana", began, nil) {
			t.Errorf("it is the answer of the %s turn, and nothing shows that", b.id)
		}
		rows, err := r.st.ListOutboundSince(began, 50)
		if err != nil {
			t.Fatal(err)
		}
		if own, _ := r.a.ownSends(b, began, rows); len(own) != 1 {
			t.Errorf("the %s turn leaves it to the other, which may not tell of it", b.id)
		}
	}
}

// What had gone to the chat could not be read as the turn began: a send of that
// second is in doubt, as when the list of recent sends could not be read.
func TestAnUnreadChatAtTheStartIsMarked(t *testing.T) {
	r := laneAgent(t, "", nil)
	r.spoil(operatorChat, "inbound")
	if got := r.a.sentTo(operatorChat); !got[olderUnread] {
		t.Errorf("it says %v, and not that it could not be read", got)
	}
	r.unspoil()
	if got := r.a.sentTo(operatorChat); got[olderUnread] {
		t.Error("it was read, and says that it was not")
	}
}

// The report of a turn over several events says that its sends could not be
// read, and says nothing of it when there is only nothing to report.
func TestAReportOverSeveralEventsSaysItCouldNotReadTheSends(t *testing.T) {
	a := policyAgent(t, policy.Default())
	r := &laneRig{t: t, st: a.store}
	var got []string
	a.SetOperatorReport(func(text string) error { got = append(got, text); return nil })
	in := turnInput{events: []bus.Event{accountEvent(false), accountEvent(false)}}
	a.deliverReport(in, in.events[0], time.Now(), "Done.")
	if len(got) != 0 {
		t.Fatalf("nothing was sent, and it reports %q", got)
	}
	r.spoil("another-chat", "outbound")
	a.deliverReport(in, in.events[0], time.Now(), "Done.")
	if len(got) != 1 || got[0] != sentUnreadLine {
		t.Errorf("it reports %q, want that the sends could not be read", got)
	}
}
