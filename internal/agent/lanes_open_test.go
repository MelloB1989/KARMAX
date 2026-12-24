package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// A burst too long to be shown whole: the turns that cannot have all of it are
// told to read, refused what acts, and leave their messages open. The last has
// nothing after it, and acts.
func TestATurnThatCannotReadTheWholeBurstDoesNotAct(t *testing.T) {
	r := laneAgent(t, "0s", (&heard{}).listen)
	send, look := &lookTool{name: "comms.send"}, &lookTool{name: "look.up", readOnly: true}
	type tried struct {
		only            bool
		send, look, who bool
	}
	var got []tried
	refused := func(ctx context.Context, tl tools.Tool) bool {
		res, _ := r.a.executeRecorded(ctx, tl, map[string]any{"target": "a-client", "content": "it"})
		return res.IsError
	}
	release := r.busyWith()
	var evs []bus.Event
	for i := range 160 {
		evs = append(evs, says(operatorChat, fmt.Sprintf("part %03d ", i)+strings.Repeat("words ", 320)))
	}
	r.send(evs...)
	r.waitScreened(160)
	r.session.mu.Lock()
	r.session.during = func(p string) {
		mine := r.inTurn()
		got = append(got, tried{only: strings.Contains(p, "## Only read this"), send: refused(mine, send), look: refused(mine, look),
			who: refused(context.Background(), send)})
	}
	r.session.mu.Unlock()
	release()
	r.waitIdle()
	if len(got) < 3 {
		t.Fatalf("%d turns", len(got))
	}
	for i, g := range got {
		last := i == len(got)-1
		if i == 0 && !g.only || last && g.only {
			t.Errorf("turn %d of %d may only read: %v", i+1, len(got), g.only)
		}
		if g.send != g.only || g.look || g.who {
			t.Errorf("turn %d, only reading %v: refused send %v, refused look %v, refused another caller %v", i+1, g.only, g.send, g.look, g.who)
		}
	}
	l := r.a.laneSet()
	l.mu.Lock()
	open := l.stillOpen(nil)
	l.mu.Unlock()
	if len(open) == 0 || !open[0].Read || len(open[0].Left) == 0 {
		t.Errorf("nothing says what was not done: %+v", open)
	}
}

// What other people's messages left is found after more messages, after a
// restart, and in the app; two of them are told apart; one closed is gone.
func TestWhatIsLeftOpenIsKeptUntilItIsClosed(t *testing.T) {
	r := laneAgent(t, "0s", (&heard{}).listen)
	r.sentAndFailed("zebra", posted("room", "order forty widgets"), posted("room", "zebra crossing"))
	r.recovered()
	last := func(text string) string {
		t.Helper()
		n := len(r.session.turns())
		r.send(says(operatorChat, text))
		p := r.waitTurns(n + 1)[n]
		r.waitIdle()
		return p
	}
	last("what is the weather")
	if p := last("do it"); !inOrder(p, "order forty widgets", "Do not send these again", "the quote", "## What is open", "do it") || strings.Contains(p, "ask which") {
		t.Errorf("after another message:\n%s", p)
	}
	r.rebootStopped()
	if p := last("do it"); !inOrder(p, "order forty widgets", "## What is open") {
		t.Errorf("after a restart:\n%s", p)
	}
	note, lent := r.a.appChatNotes(context.WithValue(context.Background(), appChatKey{}, true))
	if !inOrder(note, "order forty widgets", "the quote", "## What is open") || len(lent) != 1 {
		t.Errorf("the app is told:\n%s", note)
	}
	if note, _ := r.a.appChatNotes(context.Background()); note != "" {
		t.Errorf("a workflow is told:\n%s", note)
	}

	r.sentAndFailed("heron", posted("room", "paint the fence"), posted("room", "heron on the roof"))
	r.recovered()
	p := last("do it")
	if !inOrder(p, "2 things above are open", "ask which") || !strings.Contains(p, "paint the fence") || !strings.Contains(p, "order forty widgets") {
		t.Errorf("with two open:\n%s", p)
	}
	r.closeAllOpen()
	if p := last("do it"); strings.Contains(p, "What is open") || strings.Contains(p, "widgets") {
		t.Errorf("once closed:\n%s", p)
	}
	r.rebootStopped()
	if p := last("do it"); strings.Contains(p, "widgets") {
		t.Errorf("closed, and back after a restart:\n%s", p)
	}
	if res, _ := r.a.ExecuteTool(context.Background(), "left.close", map[string]any{"id": "none"}); !res.IsError {
		t.Error("closed what is not open")
	}
}

// A turn given up as failed finishes: the operator hears that nothing is left.
func TestATurnThatFinishesLateLeavesNothingOpen(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", h.listen)
	var late func(HarnessTurn)
	s := &cutSender{turn: func(ctx context.Context, p string) (HarnessTurn, error) {
		if late == nil {
			late = LateReplyFrom(ctx)
			return HarnessTurn{ToolCalls: shellCalls(2), TimedOut: true}, errors.New("turn timed out")
		}
		return HarnessTurn{Available: true, Text: "ok"}, nil
	}}
	release := r.busyWith()
	r.a.SetHarnessBrain(withFallback(s))
	r.send(hook("two", "second job"))
	r.waitScreened(1)
	release()
	eventually(t, "told", func() bool { return len(h.all()) == 1 })
	r.waitIdle()
	if got := h.all()[0]; !strings.Contains(got, "couldn't finish something that came in") || !strings.Contains(got, "make things") {
		t.Errorf("told %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(s.turns()); n != 1 {
		t.Fatalf("%d turns: it was run again", n)
	}
	late(HarnessTurn{Available: true, Text: "Finished."})
	if got := h.all(); len(got) != 2 || !strings.Contains(got[1], "has finished after all") {
		t.Errorf("told %q", got)
	}
	r.send(says(operatorChat, "do it"))
	r.waitIdle()
	if ps := s.turns(); strings.Contains(ps[len(ps)-1], "part-way") {
		t.Errorf("still open:\n%s", ps[len(ps)-1])
	}
}

// Past the bound the oldest news is counted. What the operator writes, and what
// anybody writes to them directly, is not; the count outlives a restart, and
// the operator is told once.
func TestOnlyNewsIsFolded(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "5")
	t.Setenv("KARMAX_COALESCE_MAX", "12")
	r := laneAgent(t, "0s", (&heard{}).listen)
	release := r.busyWith()
	defer func() { release() }()
	direct := func(text string) bus.Event {
		e := sources.Event{Source: "gchat", Account: "acct", Key: "dm-" + text, Title: "Dana", Summary: text, At: time.Now(),
			Data:         map[string]any{"space_type": "DIRECT_MESSAGE"},
			Conversation: bus.Conversation{Channel: "gchat", ID: "dm", Person: "dana"}}.BusEvent("a")
		if e.ID == "" {
			e.ID = "dm-" + text
		}
		return e
	}
	var people []string
	for i := range 9 {
		mine, theirs := fmt.Sprintf("operator %d.", i), fmt.Sprintf("direct %d.", i)
		people = append(people, mine, theirs)
		m := says(operatorChat, mine)
		m.Payload["is_group"] = true // theirs for who wrote it, not for being direct
		r.send(m, direct(theirs))
	}
	for i := range 30 {
		r.send(posted("busy room", fmt.Sprintf("news %d.", i)))
	}
	for i := range 4 {
		r.send(posted(fmt.Sprintf("room %d", i), "elsewhere"))
	}
	notes, _ := r.st.ListNotifications(20)
	told := 0
	for _, n := range notes {
		if strings.Contains(n.Title, "More came in") {
			told++
		}
	}
	if told != 1 {
		t.Errorf("told %d times", told)
	}
	release()
	release = func() {}
	r.waitIdle()
	all := strings.Join(r.session.turns(), "\n")
	for _, w := range people {
		if !strings.Contains(all, w) {
			t.Errorf("%q was folded", w)
		}
	}
	if !strings.Contains(all, "older item(s) from") {
		t.Errorf("nothing is counted:\n%s", all)
	}
	if strings.Contains(all, "news 3.") {
		t.Error("old news was read in full")
	}
}

func TestACountOutlivesARestart(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	r := laneAgent(t, "0s", (&heard{}).listen)
	r.busyWith()
	for i := range 20 {
		r.send(posted("room", fmt.Sprintf("news %d.", i)))
	}
	r.waitScreened(3)
	r.rebootStopped()
	r.waitIdle()
	if all := strings.Join(r.session.turns(), "\n"); !strings.Contains(all, "17 older item(s) from ") || !strings.Contains(all, "news 19.") {
		t.Errorf("after a restart:\n%s", all)
	}
}

// Only a call that shows it is the turn's is the turn's.
func TestASendIsItsTurnsOnlyWithItsToken(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	send := &lookTool{name: "comms.send"}
	r.session.during = func(string) {
		for who, ctx := range map[string]context.Context{"mine": r.inTurn(),
			"another agent's": r.a.laneContext(context.Background(), &turnBatch{id: "x", of: "b"}), "nobody's": context.Background()} {
			_, _ = r.a.executeRecorded(ctx, send, map[string]any{"target": "a-client", "content": who})
		}
		id, _ := r.a.CurrentBatch()
		sends, err := r.st.TurnSends(id)
		if err != nil || len(sends) != 1 || sends[0].Content != "mine" {
			t.Errorf("the turn is on record as sending %+v %v", sends, err)
		}
		if sends, err := r.st.TurnSends("x"); err != nil || len(sends) != 0 {
			t.Errorf("another agent's turn is on record as sending %+v %v", sends, err)
		}
	}
	r.send(says(operatorChat, "hello"))
	r.waitTurns(1)
	r.waitIdle()
}

// The operator's chat is known by the channel a send went by, whatever it is.
func TestASendToTheOperatorIsNamedByItsOwnChannel(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	r.a.operatorChats = append(r.a.operatorChats, operatorChatSet{kind: "telegram", chats: map[string]bool{"777": true}})
	r.a.commsChannels = []CommsChannelInfo{{KarmaxChannelID: "tg", Type: "telegram"}, {KarmaxChannelID: "wa", Type: "whatsapp"}}
	for channel, you := range map[string]bool{"tg": true, "wa": false} {
		got := r.a.withSent(nil, &turnDid{Sent: []store.TurnSend{{ChannelID: channel, Chat: "777", Content: "hi", Status: store.SendSent}}})
		if len(got) != 1 || strings.HasPrefix(got[0], "sent to you") != you {
			t.Errorf("by %s: %q", channel, got)
		}
	}
}

// The harness's own shell cannot be refused it, so a turn that may only read
// does not go there.
func TestATurnThatMayOnlyReadLeavesTheSessionAlone(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	var asked []string
	h := NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		asked = append(asked, p)
		return "read", nil, nil
	}})
	for _, reading := range []bool{true, false} {
		ctx := r.a.laneContext(context.Background(), &turnBatch{reading: reading})
		if _, _, err := h.ProcessMessageWithheld(ctx, "x", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(asked) != 1 || len(r.session.turns()) != 1 {
		t.Errorf("the session had %d turns and the model behind it %d", len(r.session.turns()), len(asked))
	}
}
