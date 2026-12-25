package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// fakeClock moves only when told to.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	nextID int
	timers map[int]fakeTimer
}

type fakeTimer struct {
	at time.Time
	f  func()
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Now(), timers: map[int]fakeTimer{}}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	id := c.nextID
	c.timers[id] = fakeTimer{at: c.now.Add(d), f: f}
	return func() {
		c.mu.Lock()
		delete(c.timers, id)
		c.mu.Unlock()
	}
}

// advance moves the clock, firing what falls due in order.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	end := c.now.Add(d)
	for {
		first := -1
		for id, t := range c.timers {
			if !t.at.After(end) && (first < 0 || t.at.Before(c.timers[first].at)) {
				first = id
			}
		}
		if first < 0 {
			break
		}
		t := c.timers[first]
		delete(c.timers, first)
		if t.at.After(c.now) {
			c.now = t.at
		}
		c.mu.Unlock()
		t.f()
		c.mu.Lock()
	}
	c.now = end
	c.mu.Unlock()
}

// session is the harness: it records each turn, and holds it while gated.
type session struct {
	mu      sync.Mutex
	prompts []string
	gate    chan struct{}
	reply   func(prompt string) string
	during  func(prompt string)
	err     error
	fail    func(prompt string) error
	// probes is how often it was only asked whether it answers.
	probes int
}

func (s *session) Send(ctx context.Context, _, _, text string) (HarnessTurn, error) {
	s.mu.Lock()
	if text == laneProbePrompt {
		defer s.mu.Unlock()
		s.probes++
		if s.err != nil {
			return HarnessTurn{}, s.err
		}
		if s.fail != nil {
			if err := s.fail(text); err != nil {
				return HarnessTurn{}, err
			}
		}
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.prompts = append(s.prompts, text)
	gate, reply, during, err, fail := s.gate, s.reply, s.during, s.err, s.fail
	s.mu.Unlock()
	if during != nil {
		during(text)
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return HarnessTurn{}, ctx.Err()
		}
	}
	if err == nil && fail != nil {
		err = fail(text)
	}
	if err != nil {
		return HarnessTurn{}, err
	}
	out := "It is a quarter past four."
	if reply != nil {
		out = reply(text)
	}
	return HarnessTurn{Available: true, Text: out}, nil
}

func (s *session) turns() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prompts...)
}

// hold makes every turn from now wait; the func lets them all go.
func (s *session) hold() (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := make(chan struct{})
	s.gate = g
	return func() {
		s.mu.Lock()
		if s.gate == g {
			s.gate = nil
		}
		s.mu.Unlock()
		close(g)
	}
}

// chats is what reached people.
type chats struct {
	mu   sync.Mutex
	sent []string
}

func (c *chats) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent...)
}

type laneRig struct {
	t       *testing.T
	path    string
	a       *Agent
	st      *store.Store
	clock   *fakeClock
	session *session
	chats   *chats
	prepare func(*Agent)
	// noEngine leaves the agent as the runtime has it just after the start.
	noEngine bool
	// noQuiet: lanes on with no quiet wait (laneAgent "0s").
	noQuiet bool
	// fallback answers what the session does not; nil is none.
	fallback Brain
	stop     context.CancelFunc
}

const operatorChat = "op"

// laneAgent starts an agent with KARMAX_COALESCE as given on a store of its
// own. prepare runs before it starts.
func laneAgent(t *testing.T, coalesce string, prepare func(*Agent)) *laneRig {
	t.Helper()
	noQuiet := coalesce == "0s" // lanes on, each turn at once; the switch reads 0s as off
	if noQuiet {
		coalesce = "on"
	}
	t.Setenv("KARMAX_COALESCE", coalesce)
	r := &laneRig{t: t, path: filepath.Join(t.TempDir(), "k.db"), clock: newFakeClock(), session: &session{}, chats: &chats{}, prepare: prepare, noQuiet: noQuiet}
	r.boot()
	return r
}

// boot is a process starting on the rig's database.
func (r *laneRig) boot() {
	r.t.Helper()
	s, err := store.New(r.path, zap.NewNop())
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { s.Close() })
	ctx, stop := context.WithCancel(context.Background())
	r.t.Cleanup(stop)
	dir := r.t.TempDir()
	a := NewAgent(AgentDef{ID: "a", Name: "A", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(s, "", zap.NewNop()), s,
		memory.NewManager("a", "a", dir, s, zap.NewNop()), nil, nil, zap.NewNop())
	a.SetOperatorChats([]string{operatorChat})
	out := r.chats
	a.SetCommsSend(func(_, target, content string) error {
		out.mu.Lock()
		out.sent = append(out.sent, target+": "+content)
		n := len(out.sent)
		out.mu.Unlock()
		return s.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprintf("out-%s-%d", dir, n), ChannelID: target,
			ChannelType: "whatsapp", Direction: "outbound", Content: content})
	})
	a.laneDeps.clock, a.laneDeps.noQuiet = r.clock, r.noQuiet
	if r.prepare != nil {
		r.prepare(a)
	}
	if err := a.Start(ctx); err != nil {
		r.t.Fatal(err)
	}
	a.memoryModel, a.summaryModel = nil, nil
	r.a, r.st, r.stop = a, s, stop
	if !r.noEngine {
		a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", r.fallback))
	}
}

func (r *laneRig) send(evs ...bus.Event) {
	r.t.Helper()
	for _, e := range evs {
		// As the router does: the journal row first, then the agent.
		raw := []byte("{}")
		if _, err := r.st.StartAgentTurn(store.AgentTurn{ID: "turn-" + e.ID, AgentID: "a", EventID: e.ID, EventKind: string(e.Kind),
			EventJSON: string(raw), Attempt: 1, StartedAt: time.Now()}); err != nil {
			r.t.Fatal(err)
		}
		if err := r.a.Send(e); err != nil {
			r.t.Fatal(err)
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func (r *laneRig) waitTurns(n int) []string {
	r.t.Helper()
	eventually(r.t, fmt.Sprintf("%d turns (had %d)", n, len(r.session.turns())), func() bool { return len(r.session.turns()) >= n })
	return r.session.turns()
}

// waitScreened waits until n events are screened and waiting.
func (r *laneRig) waitScreened(n int) {
	r.t.Helper()
	l := r.a.laneSet()
	eventually(r.t, fmt.Sprintf("%d events waiting", n), func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		got := 0
		for _, q := range l.queues {
			for _, w := range q.events {
				if w.screened {
					got++
				}
			}
		}
		return got == n
	})
}

// waitIdle waits until nothing is waiting, running or open on disk.
func (r *laneRig) waitIdle() {
	r.t.Helper()
	l := r.a.laneSet()
	eventually(r.t, "idle", func() bool {
		l.mu.Lock()
		quiet := len(l.known) == 0 && len(l.queues) == 0 && !l.busy
		l.mu.Unlock()
		if !quiet {
			return false
		}
		evs, bs, err := r.st.OpenLanes("a")
		return err == nil && len(evs) == 0 && len(bs) == 0
	})
}

// openBatches is the id of every turn batch open now.
func openBatches(t *testing.T, r *laneRig) []string {
	t.Helper()
	_, bs, err := r.st.OpenLanes("a")
	if err != nil {
		t.Fatalf("open lanes: %v", err)
	}
	ids := make([]string, len(bs))
	for i, b := range bs {
		ids[i] = b.ID
	}
	return ids
}

// anyOpen reports whether any of the named batches is still open.
func anyOpen(r *laneRig, ids []string) bool {
	_, bs, err := r.st.OpenLanes("a")
	if err != nil {
		return true
	}
	for _, b := range bs {
		if slices.Contains(ids, b.ID) {
			return true
		}
	}
	return false
}

var msgN int

func says(chat, text string) bus.Event {
	msgN++
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{
		"channel_id": chat, "karmax_channel_id": "wa", "channel_type": "whatsapp", "sender_id": "p-" + chat, "sender_name": "P",
		"content": text, "message_id": fmt.Sprintf("m%d", msgN), "id": fmt.Sprintf("m%d", msgN),
	})
	if chat == operatorChat {
		e.Payload["audience"] = "dm" // the operator's own chat is with one person; with circles a group is never theirs
	}
	e.ID = fmt.Sprintf("ev-%d", msgN)
	return e
}

// own is a prompt without what it says came after the turn's events.
func own(p string) string {
	from := strings.Index(p, "## What came after")
	if from < 0 {
		return p
	}
	rest := p[from+3:]
	return p[:from] + rest[strings.Index(rest, "\n## ")+1:]
}

// closeAllOpen is a turn having dealt with what was open.
func (r *laneRig) closeAllOpen() {
	r.t.Helper()
	l := r.a.laneSet()
	l.mu.Lock()
	open := l.stillOpen(nil)
	l.mu.Unlock()
	if len(open) == 0 {
		r.t.Fatal("nothing is open")
	}
	for _, d := range open {
		if res, err := r.a.ExecuteTool(context.Background(), "left.close", map[string]any{"id": d.ID}); err != nil || res.IsError {
			r.t.Fatalf("%v %+v", err, res)
		}
	}
}

// inTurn is the context of a call by the session, during its turn.
func (r *laneRig) inTurn() context.Context {
	l := r.a.laneSet()
	return FromSession(context.Background(), r.a.laneContext(context.Background(), l.currentTurn()))
}

// posted is a message in a conversation read from a source: not the
// operator's, not urgent, and worked by a turn.
func posted(conv, text string) bus.Event {
	msgN++
	e := sources.Event{Source: "slack", Account: "acct", Key: fmt.Sprintf("k%d", msgN), Title: "message in " + conv, Summary: text,
		Conversation: bus.Conversation{Channel: "slack", ID: conv}, At: time.Now()}.BusEvent("a")
	if e.ID == "" {
		e.ID = fmt.Sprintf("ev-%d", msgN)
	}
	return e
}

// hook is a webhook about a task: in no chat, and on nobody's account.
func hook(task, text string) bus.Event {
	msgN++
	// Signed, as KARMAX's own fleet route is: an unsigned one is nobody's.
	e := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "fleet", "body": fmt.Sprintf(`{"task":%q,"text":%q}`, task, text),
		bus.PayloadSenderVerified: true})
	e.ID = fmt.Sprintf("ev-%d", msgN)
	return e
}

// inOrder reports that every part is in text, each after the one before.
func inOrder(text string, parts ...string) bool {
	for _, p := range parts {
		i := strings.Index(text, p)
		if i < 0 {
			return false
		}
		text = text[i+len(p):]
	}
	return true
}

// busyWith occupies the session with an unrelated turn.
func (r *laneRig) busyWith() (release func()) {
	r.t.Helper()
	release = r.session.hold()
	n := len(r.session.turns())
	r.send(posted("elsewhere", "occupying"))
	r.waitTurns(n + 1)
	return release
}

func TestUnsetNothingChanges(t *testing.T) {
	for _, v := range []string{"", "  ", "soon", "-1s"} {
		r := laneAgent(t, v, nil)
		if r.a.laneSet() != nil {
			t.Fatalf("KARMAX_COALESCE=%q made lanes", v)
		}
		release := r.busyWith()
		r.send(says(operatorChat, "one"))
		r.send(says(operatorChat, "two"))
		release()
		got := r.waitTurns(3)
		if strings.Contains(strings.Join(got, "\n"), "arrived before you could start") {
			t.Fatal("a turn was shared")
		}
		if evs, bs, err := r.st.OpenLanes("a"); err != nil || len(evs)+len(bs) != 0 {
			t.Fatalf("lane rows without lanes: %d %d %v", len(evs), len(bs), err)
		}
	}
}

func TestAtZeroATurnTakesAllThatIsWaitingInItsLane(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	r.send(posted("room", "first thing"), posted("other", "unrelated"), posted("room", "second thing"), posted("room", "third thing"))
	r.waitScreened(4)
	release()
	got := r.waitTurns(3)
	r.waitIdle()
	if got = r.session.turns(); len(got) != 3 {
		t.Fatalf("%d turns, want 3", len(got))
	}
	if !inOrder(got[1], "3 things arrived", "1 of 3", "first thing", "2 of 3", "second thing", "3 of 3", "third thing") || strings.Contains(got[1], "unrelated") {
		t.Fatalf("the burst's turn:\n%s", got[1])
	}
	if !strings.Contains(got[2], "unrelated") {
		t.Fatalf("the other lane's turn:\n%s", got[2])
	}
}

// With nothing running, 0 s waits for nobody.
func TestAtZeroALoneEventStartsAtOnce(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	e := posted("room", "hello")
	r.send(e)
	if got := r.waitTurns(1); strings.Contains(got[0], "arrived before you could start") {
		t.Fatalf("one event is given its own prompt:\n%s", got[0])
	}
	r.waitIdle()
	if row, ok, _ := r.st.AgentTurnByEvent(e.ID); !ok || row.Status != store.TurnOK {
		t.Fatalf("journal row %+v %v", row, ok)
	}
}

func TestAtFiveSecondsALaneWaitsForQuiet(t *testing.T) {
	r := laneAgent(t, "5s", nil)
	r.send(posted("room", "one"))
	r.waitScreened(1)
	r.clock.advance(4999 * time.Millisecond)
	// The last millisecond: it is taken too, and the quiet starts over.
	r.send(posted("room", "two"))
	r.waitScreened(2)
	r.clock.advance(4999 * time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if n := len(r.session.turns()); n != 0 {
		t.Fatalf("%d turns before the lane was quiet", n)
	}
	r.clock.advance(time.Millisecond)
	got := r.waitTurns(1)
	r.waitIdle()
	if len(r.session.turns()) != 1 || !inOrder(got[0], "one", "two") {
		t.Fatalf("turns %q", r.session.turns())
	}
}

func TestALaneThatIsNeverQuietWaitsTwentySeconds(t *testing.T) {
	r := laneAgent(t, "5s", nil)
	for i := range 5 {
		r.send(posted("room", fmt.Sprintf("part %d", i)))
		r.waitScreened(i + 1)
		if i < 4 {
			r.clock.advance(4 * time.Second)
		}
	}
	r.clock.advance(3999 * time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if n := len(r.session.turns()); n != 0 {
		t.Fatalf("%d turns before 20 s", n)
	}
	r.clock.advance(time.Millisecond)
	if got := r.waitTurns(1); !inOrder(got[0], "part 0", "part 4") {
		t.Fatalf("turn:\n%s", got[0])
	}
	r.waitIdle()
}

func TestTheOperatorAndUrgentEventsNeverWait(t *testing.T) {
	r := laneAgent(t, "5s", nil)
	r.send(says(operatorChat, "do this now"))
	r.waitTurns(1)
	r.send(alarm("cpu", false))
	r.waitTurns(2)
	r.waitIdle() // on a clock that never moved
}

func TestFiveHundredAlarmsWaitForTheOperator(t *testing.T) {
	// Alarms on separate accounts, so none of them can share a turn.
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	for i := range 500 {
		r.send(sources.Event{Source: "aws", Account: fmt.Sprintf("acct-%d", i), Key: "cpu", Title: "cpu is in ALARM",
			Condition: "alarm/cpu", Urgent: true, At: time.Now()}.BusEvent("a"))
	}
	r.waitScreened(500)
	r.send(says(operatorChat, "are you there"))
	r.waitScreened(501)
	again := r.session.hold()
	release()
	if got := r.waitTurns(2); !strings.Contains(got[1], "are you there") {
		t.Fatalf("next was:\n%s", got[1])
	}
	again()
}

func TestAStormOnOneAccountIsOneTurn(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	var names []string
	for i := range 30 {
		names = append(names, fmt.Sprintf("alarm-%02d", i))
		r.send(alarm(names[i], false))
	}
	r.waitScreened(30)
	release()
	got := r.waitTurns(2)
	r.waitIdle()
	if n := len(r.session.turns()); n != 2 {
		t.Fatalf("%d turns, want 2", n)
	}
	if !inOrder(got[1], names...) || !strings.Contains(got[1], "21 to 30 of 30, one line each") {
		t.Fatalf("not every alarm is in the turn, in order:\n%s", got[1])
	}
}

func TestAfterTenMinutesALaneIsUrgent(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	r.send(posted("room", "an old question"))
	r.waitScreened(1)
	r.clock.advance(5 * time.Minute)
	r.send(alarm("cpu", false))
	r.waitScreened(2)
	r.clock.advance(5 * time.Minute)
	release()
	if got := r.waitTurns(3); !strings.Contains(got[1], "an old question") {
		t.Fatalf("the alarm went ahead of what had waited ten minutes:\n%s", got[1])
	}
	r.waitIdle()
}

func TestTwoLanesFoundToBeOneItemShareATurn(t *testing.T) {
	item := func(_ context.Context, e bus.Event) string {
		s, _ := e.Payload["body"].(string)
		switch {
		case strings.Contains(s, "invoice"):
			return "item-1"
		case strings.Contains(s, "billing"):
			return "item-2"
		}
		return ""
	}
	for _, joined := range []bool{false, true} {
		r := laneAgent(t, "1ns", func(a *Agent) { a.SetItemResolver(item) })
		release := r.busyWith()
		r.send(hook("t1", "the invoice is wrong"), hook("t2", "a billing mistake"), hook("t3", "the invoice again"), hook("t4", "lunch"))
		r.waitScreened(4)
		if joined {
			if err := r.a.JoinItems("item-2", "item-1"); err != nil {
				t.Fatal(err)
			}
		}
		release()
		r.waitTurns(3)
		r.waitIdle()
		got := r.session.turns()
		if !inOrder(got[1], "the invoice is wrong", "the invoice again") || strings.Contains(got[1], "lunch") {
			t.Fatalf("one item's turn:\n%s", got[1])
		}
		if want := map[bool]int{false: 4, true: 3}[joined]; len(got) != want {
			t.Fatalf("joined %v: %d turns, want %d", joined, len(got), want)
		}
		if joined != strings.Contains(got[1], "a billing mistake") {
			t.Fatalf("joined %v:\n%s", joined, got[1])
		}
	}
}

func TestABurstFromTheOperatorIsAnsweredOnce(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	r.send(says(operatorChat, "book the table"), says(operatorChat, "for four"), says(operatorChat, "at eight"))
	r.waitScreened(3)
	release()
	r.waitIdle()
	if got := r.chats.all(); len(got) != 1 {
		t.Fatalf("answers: %q", got)
	}
}

// startOfASecond waits for one, so what follows fits inside it.
func startOfASecond() {
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
}

// The outbound record is kept to the second. A turn that starts in the second
// the last answer went must not take that answer for its own and stay silent.
func TestATurnDoesNotTakeTheLastTurnsAnswerForItsOwn(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	r.session.reply = func(p string) string {
		if strings.Contains(p, "the second question") {
			return "the second answer"
		}
		return "the first answer"
	}
	startOfASecond()
	r.send(says(operatorChat, "the first question"))
	eventually(t, "the first answer", func() bool { return len(r.chats.all()) == 1 })
	r.send(says(operatorChat, "the second question"))
	r.waitTurns(2)
	r.waitIdle()
	if got := r.chats.all(); len(got) != 2 || !strings.Contains(got[1], "the second answer") {
		t.Fatalf("answers: %q", got)
	}
}

func TestWhatWasDeletedOrEditedWhileWaiting(t *testing.T) {
	revise := func(e bus.Event, kind, text string) bus.Event {
		c := says(operatorChat, text)
		c.Payload["revision"], c.Payload["revision_of"] = kind, messageID(e)
		return c
	}
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	one, two := says(operatorChat, "pay the blue one"), says(operatorChat, "tell nobody SECRET")
	r.send(one, two, revise(one, "edited", "pay the red one"), revise(two, "deleted", ""))
	r.waitScreened(4)
	release()
	got := r.waitTurns(2)
	r.waitIdle()
	if !strings.Contains(got[1], "pay the red one") || strings.Contains(got[1], "blue") || strings.Contains(got[1], "SECRET") {
		t.Fatalf("the turn:\n%s", got[1])
	}

	release = r.busyWith()
	gone := says(operatorChat, "never mind")
	r.send(gone, revise(gone, "deleted", ""))
	r.waitScreened(2)
	release()
	r.waitIdle()
	if n := len(r.session.turns()); n != 3 {
		t.Fatalf("%d turns, want 3: a message deleted before anybody read it needs none", n)
	}
}

// Delivered again while its turn runs: the bus and the start-up recovery both
// may.
func TestADuplicateDuringTheTurnRunsNothing(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.session.hold()
	e := says(operatorChat, "just once")
	r.send(e)
	r.waitTurns(1)
	for range 3 {
		if err := r.a.Send(e); err != nil {
			t.Fatal(err)
		}
	}
	release()
	r.waitIdle()
	if err := r.a.Send(e); err != nil { // and after it
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(r.session.turns()); n != 1 || len(r.chats.all()) != 1 {
		t.Fatalf("%d turns, answers %q", n, r.chats.all())
	}
}

// When the turns of a burst all fail though the model answers, each event is
// tried once with the others, once alone with what came after it, and once
// without, and no more.
func TestAFailedTurnFailsEveryEventInIt(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	a, b := posted("room", "x"), posted("room", "y")
	r.send(a, b)
	r.waitScreened(2)
	r.failOn("## ") // every turn, and not the question whether it answers
	release()
	r.waitTurns(2)
	r.waitIdle()
	for _, e := range []bus.Event{a, b} {
		if row, ok, _ := r.st.AgentTurnByEvent(e.ID); !ok || row.Status != store.TurnFailed {
			t.Fatalf("%s: %+v", e.ID, row)
		}
	}
	if n := len(r.session.turns()); n != 5 {
		t.Fatalf("%d turns, want the one before, the shared one, two for the first and one for the last", n)
	}
}

// A chat with KARMAX waits for the session with the lanes, ahead of all but
// other people waiting.
func TestAChatWaitsWithTheLanesAndGoesFirst(t *testing.T) {
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	r.send(posted("room", "waiting its turn"))
	r.waitScreened(1)
	done := make(chan error, 1)
	go func() {
		_, _, err := r.a.ChatDetailedWithheld(context.Background(), "a direct question", nil, nil)
		done <- err
	}()
	l := r.a.laneSet()
	eventually(t, "the chat is waiting", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return len(l.asks) == 1 })
	release()
	got := r.waitTurns(3)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got[1], "a direct question") {
		t.Fatalf("first was:\n%s", got[1])
	}
	r.waitIdle()
}

func TestHeavyWorkATaskTakesDoesNotWaitForTheSession(t *testing.T) {
	owner := &fakeOwner{}
	r := laneAgent(t, "1ns", func(a *Agent) {
		a.SetTaskOwner(owner)
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) {
			if s, _ := e.Payload["content"].(string); strings.Contains(s, "rebuild") {
				e.Meta = map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexEffort: effortHeavy}
			}
			return e, true
		})
	})
	release := r.busyWith()
	defer release()
	r.send(says(operatorChat, "rebuild everything"))
	eventually(t, "the task took it", func() bool { owner.mu.Lock(); defer owner.mu.Unlock(); return len(owner.handoffs) == 1 })
}
