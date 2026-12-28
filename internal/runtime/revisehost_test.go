package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// rereadLog is a chat-memory syncer that writes down what reaches it.
type rereadLog struct {
	mu    sync.Mutex
	again [][]chatmemory.Message
	chats []chatmemory.Chat
	gone  []string
}

func (r *rereadLog) Again(_ context.Context, chat chatmemory.Chat, ms ...chatmemory.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.again, r.chats = append(r.again, ms), append(r.chats, chat)
	return nil
}

func (r *rereadLog) Gone(_ context.Context, chat chatmemory.Chat, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gone = append(r.gone, chat.ID+" "+id)
	return nil
}

func bothOn(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	t.Setenv("KARMAX_MEMORY_FACTS", "1")
}

// testReviser is a memoryReviser whose flushes run when the test says.
func testReviser(t *testing.T, now *time.Time) (*memoryReviser, *rereadLog, *[]func()) {
	t.Helper()
	m := newMemoryReviser(zap.NewNop())
	var pending []func()
	m.After = func(_ time.Duration, f func()) { pending = append(pending, f) }
	m.Now = func() time.Time { return *now }
	log := &rereadLog{}
	m.Attach("whatsapp", log)
	m.Attach("gchat", log)
	return m, log, &pending
}

func runPending(p *[]func()) {
	fs := *p
	*p = nil
	for _, f := range fs {
		f()
	}
}

var waEdit = comms.Revised{Service: "whatsapp", Account: "wa", Chat: "team@g.us", MessageID: "M1", Kind: comms.RevisionEdited,
	Text: "meet at 5", By: "111@s.whatsapp.net", Author: "111@s.whatsapp.net", At: time.Unix(2000, 0), Sent: time.Unix(1000, 0)}

// With either switch off nothing is wired: no reviser, no roster, and a
// revision handed in reaches no loop.
func TestRevisionsReachMemoryOnlyWithBothSwitches(t *testing.T) {
	for _, c := range []struct{ revisions, facts string }{{"", "1"}, {"1", ""}, {"", ""}, {"1", "off"}} {
		t.Setenv("KARMAX_COMMS_REVISIONS", c.revisions)
		t.Setenv("KARMAX_MEMORY_FACTS", c.facts)
		s := testStore(t)
		mgr := comms.NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
		if r := startRevisions(mgr, nil, zap.NewNop()); r != nil {
			t.Errorf("%+v: wired", c)
		}
		var none *memoryReviser
		src := chatmemory.NewWacli("http://192.0.2.1:1")
		if got := none.withRoster("whatsapp", src); got != src {
			t.Errorf("%+v: the source was changed", c)
		}
		now := time.Now()
		m, log, pending := testReviser(t, &now)
		_ = m.Revise(context.Background(), waEdit)
		_ = m.Revise(context.Background(), comms.Revised{Service: "whatsapp", Chat: "team@g.us", MessageID: "M2", Kind: comms.RevisionDeleted})
		runPending(pending)
		m.Flush(context.Background())
		if len(log.again)+len(log.gone) != 0 {
			t.Errorf("%+v: memory was told %+v", c, log)
		}
		if got := m.withRoster("whatsapp", src); got != src {
			t.Errorf("%+v: the source got a roster", c)
		}
	}
}

// A chat-memory loop started with nothing wired is the loop as before.
func TestALoopWithoutRevisionsIsAsBefore(t *testing.T) {
	var loops []string
	d := chatMemoryDeps{Store: testStore(t), Getenv: func(string) string { return "" }, Home: t.TempDir(),
		Log: zap.NewNop(), Covered: &sources.MemorySync{}, Register: func(l loopkit.Loop) { loops = append(loops, l.Name) }}
	if !waMemory.start(d, chatmemory.NewWacli("http://192.0.2.1:1"), nil, nil) || len(loops) != 1 {
		t.Fatalf("loops %v", loops)
	}
}

// Both on: the loop's syncer takes the service's revisions.
func TestALoopTakesItsServicesRevisions(t *testing.T) {
	bothOn(t)
	s := testStore(t)
	mgr := comms.NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	r := startRevisions(mgr, nil, zap.NewNop())
	if r == nil {
		t.Fatal("not wired with both switches on")
	}
	d := chatMemoryDeps{Store: s, Getenv: func(string) string { return "" }, Home: t.TempDir(), Revisions: r,
		Log: zap.NewNop(), Covered: &sources.MemorySync{}, Register: func(loopkit.Loop) {}}
	if !waMemory.start(d, chatmemory.NewWacli("http://192.0.2.1:1"), nil, nil) {
		t.Fatal("not started")
	}
	if _, ok := r.routes["whatsapp"]; !ok {
		t.Error("wa-memory's syncer takes no WhatsApp revisions")
	}
	if _, ok := r.routes["gchat"]; ok {
		t.Error("a loop that was not started takes revisions")
	}
}

// An edit is read again after a hold, with its author and when it was first
// said; a deletion goes to memory at once, and takes a held edit with it.
func TestEditsAreReadAgainAndDeletionsForgotten(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, log, pending := testReviser(t, &now)
	if err := m.Revise(context.Background(), waEdit); err != nil {
		t.Fatal(err)
	}
	if len(log.again) != 0 {
		t.Fatal("read again before the hold")
	}
	runPending(pending)
	if len(log.again) != 1 || len(log.again[0]) != 1 {
		t.Fatalf("again %+v", log.again)
	}
	got, chat := log.again[0][0], log.chats[0]
	if got.ID != "M1" || got.Content != "meet at 5" || got.Sender != waEdit.Author || !got.At.Equal(waEdit.Sent) ||
		chat.ID != "team@g.us" || chat.Account != "" || !chat.IsGroup {
		t.Errorf("read again %+v in %+v", got, chat)
	}

	edit := waEdit
	edit.MessageID = "M2"
	_ = m.Revise(context.Background(), edit)
	_ = m.Revise(context.Background(), comms.Revised{Service: "whatsapp", Account: "wa", Chat: "team@g.us", MessageID: "M2", Kind: comms.RevisionDeleted})
	runPending(pending)
	if len(log.gone) != 1 || log.gone[0] != "team@g.us M2" {
		t.Errorf("gone %v", log.gone)
	}
	if len(log.again) != 1 {
		t.Errorf("a deleted message's edit was read again: %+v", log.again)
	}
}

// A service no loop reads, an older edit after a newer one: nothing.
func TestRevisionsNoLoopTakes(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, log, pending := testReviser(t, &now)
	_ = m.Revise(context.Background(), comms.Revised{Service: "slack", Chat: "C1", MessageID: "1", Kind: comms.RevisionDeleted})
	newer, older := waEdit, waEdit
	older.Text, older.At = "meet at 3", waEdit.At.Add(-time.Minute)
	_ = m.Revise(context.Background(), newer)
	_ = m.Revise(context.Background(), older)
	runPending(pending)
	if len(log.gone) != 0 || len(log.again) != 1 || log.again[0][0].Content != "meet at 5" {
		t.Errorf("gone %v, again %+v", log.gone, log.again)
	}
}

// A hundred edits in a minute cost a few reads, and a busy hour no more
// than the hourly budget; none is lost while within the bound.
func TestABurstOfEditsCostsAFewReads(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, log, pending := testReviser(t, &now)
	for i := 0; i < 100; i++ { // one chat
		e := waEdit
		e.MessageID, e.Text, e.At = fmt.Sprintf("M%d", i), fmt.Sprintf("edit %d", i), waEdit.At.Add(time.Duration(i)*time.Second)
		_ = m.Revise(context.Background(), e)
	}
	runPending(pending)
	if len(log.again) != 1 || len(log.again[0]) != 100 {
		t.Fatalf("100 edits in one chat: %d reads", len(log.again))
	}

	log.again = nil
	for i := 0; i < 100; i++ { // a hundred chats
		e := waEdit
		e.Chat = fmt.Sprintf("room%d@g.us", i)
		_ = m.Revise(context.Background(), e)
	}
	for minute := 0; minute < 60 && len(*pending) > 0; minute++ {
		runPending(pending)
		now = now.Add(time.Minute)
	}
	if len(log.again) > m.PerHour-1 { // one read was spent above
		t.Fatalf("%d reads in an hour, budget %d", len(log.again), m.PerHour)
	}
	if first := len(log.again); first == 0 {
		t.Fatal("nothing read")
	}
	now = now.Add(time.Hour)
	for len(*pending) > 0 {
		runPending(pending)
		now = now.Add(time.Minute)
	}
	if len(log.again) != 100 {
		t.Errorf("%d of 100 chats read again in the end", len(log.again))
	}
}

// Past what may be held, the fullest chat is read at once, every edit of
// it in one re-read, rather than any being dropped; with chats that cannot
// be read, past the ceiling the fullest chat's oldest edits go.
func TestHeldEditsAreBounded(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, log, pending := testReviser(t, &now)
	m.Held, m.PerFlush = 10, 1
	var waits []time.Duration
	m.After = func(d time.Duration, f func()) { waits = append(waits, d); *pending = append(*pending, f) }
	for i := 0; i < 11; i++ {
		e := waEdit
		e.Chat, e.MessageID = "big@g.us", fmt.Sprintf("M%d", i)
		if i == 10 {
			e.Chat = "small@g.us"
		}
		_ = m.Revise(context.Background(), e)
		if i == 9 && len(waits) > 0 && waits[len(waits)-1] != m.HoldFor {
			t.Fatalf("flushed early before the bound: %v", waits)
		}
	}
	if len(waits) < 2 || waits[len(waits)-1] != 0 {
		t.Errorf("past the bound the next flush waits %v, want at once", waits)
	}
	runPending(pending)
	if len(log.again) == 0 || len(log.again[0]) != 10 || log.chats[0].ID != "big@g.us" {
		t.Fatalf("read again: %d calls, first %d messages", len(log.again), len(log.again[0]))
	}
	// Nothing can be read: held up to the ceiling, then the oldest go.
	down := &downOnce{fails: 1 << 30}
	m.Attach("whatsapp", down)
	for i := 0; i < 100; i++ {
		e := waEdit
		e.Chat, e.MessageID = fmt.Sprintf("room%d@g.us", i%3), fmt.Sprintf("N%d", i)
		_ = m.Revise(context.Background(), e)
	}
	if ceiling := m.Held * (reviseCeiling / reviseHeld); m.count > ceiling {
		t.Errorf("%d edits held, ceiling %d", m.count, ceiling)
	}
}

// A chat whose re-read keeps failing waits on its own: a healthy chat is
// read at the next flush, and the failing one does not use up the budget.
func TestAFailingChatDoesNotHoldUpAHealthyOne(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, _, pending := testReviser(t, &now)
	m.PerFlush, m.PerHour, m.HoldFor = 2, 2, time.Second
	bad := &chatFails{chat: "bad@g.us"}
	m.Attach("whatsapp", bad)
	e := waEdit
	e.Chat = "bad@g.us"
	_ = m.Revise(context.Background(), e)
	runPending(pending)
	runPending(pending) // within its wait: not tried
	if bad.tries != 1 {
		t.Fatalf("the failing chat was tried %d times before its wait was over", bad.tries)
	}
	for i := 0; i < 3; i++ {
		now = now.Add(time.Minute) // past the failing chat's wait, within the hour
		g := waEdit
		g.Chat, g.MessageID = fmt.Sprintf("good%d@g.us", i), fmt.Sprintf("G%d", i)
		_ = m.Revise(context.Background(), g)
		runPending(pending)
	}
	if bad.tries < 3 {
		t.Errorf("the failing chat was tried %d times once its waits were over", bad.tries)
	}
	if len(bad.again) != 2 {
		t.Errorf("healthy chats read %d times, want 2 (the hourly budget, untouched by the failing chat)", len(bad.again))
	}
}

// chatFails fails every re-read of one chat.
type chatFails struct {
	rereadLog
	chat  string
	tries int
}

func (c *chatFails) Again(ctx context.Context, chat chatmemory.Chat, ms ...chatmemory.Message) error {
	if chat.ID == c.chat {
		c.tries++
		return errors.New("the model is busy")
	}
	return c.rereadLog.Again(ctx, chat, ms...)
}

// A deletion while a chat is read again, by a second flush that starts and
// ends meanwhile, still keeps the deleted message's edit from being held
// again when the first read fails.
func TestASecondFlushKeepsWhatWasDeleted(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, _, pending := testReviser(t, &now)
	m.Store = testStore(t)
	r := &flushInside{m: m}
	m.Attach("whatsapp", r)
	if err := m.Revise(context.Background(), waEdit); err != nil {
		t.Fatal(err)
	}
	runPending(pending)
	if r.calls == 0 {
		t.Fatal("never read")
	}
	if m.count != 0 {
		t.Errorf("a deleted message's edit is held again: %d", m.count)
	}
	if rows, _ := m.Store.KVList(heldEditsGroup); len(rows) != 0 {
		t.Errorf("%d edits kept for a deleted message", len(rows))
	}
}

// flushInside deletes the message, runs a second flush, then fails.
type flushInside struct {
	rereadLog
	m     *memoryReviser
	calls int
}

func (f *flushInside) Again(ctx context.Context, chat chatmemory.Chat, ms ...chatmemory.Message) error {
	f.calls++
	if f.calls == 1 {
		del := waEdit
		del.Kind, del.Text = comms.RevisionDeleted, ""
		_ = f.m.Revise(ctx, del)
		f.m.Flush(ctx)
		return errors.New("the model is busy")
	}
	return f.rereadLog.Again(ctx, chat, ms...)
}

// fixedRoster says who is in a room, or that it cannot.
type fixedRoster struct {
	m     comms.Members
	known bool
	err   error
}

func (f fixedRoster) Members(context.Context, string) (comms.Members, bool, error) {
	return f.m, f.known, f.err
}

// Who was in the room decides who may be told; a room nobody can describe
// counts as not everybody, never as all.
func TestARoomsRoster(t *testing.T) {
	bothOn(t)
	src := chatmemory.NewWacli("http://192.0.2.1:1")
	chat := chatmemory.Chat{ID: "team@g.us", IsGroup: true}
	for name, c := range map[string]struct {
		roster comms.Roster
		known  bool
	}{
		"a known room":        {fixedRoster{m: comms.Members{People: []string{"111@s.whatsapp.net", "222@s.whatsapp.net"}}, known: true}, true},
		"no roster":           {nil, false},
		"an unknown room":     {fixedRoster{}, false},
		"a roster that fails": {fixedRoster{err: errors.New("down"), known: true, m: comms.Members{People: []string{"x"}}}, false},
		"an empty room":       {fixedRoster{known: true}, false},
		"a nil cached roster": {(*comms.CachedRoster)(nil), false},
	} {
		m := newMemoryReviser(zap.NewNop())
		ro := c.roster
		m.SetRoster("whatsapp", func(chatmemory.Chat) comms.Roster { return ro })
		r, ok := m.withRoster("whatsapp", src).(chatmemory.Roster)
		if !ok {
			t.Fatalf("%s: the source has no roster", name)
		}
		room, known := r.Readers(context.Background(), chat)
		if known != c.known || (known && len(room.Members) != 2) || (!known && len(room.Members) != 0) {
			t.Errorf("%s: room %+v known %v", name, room, known)
		}
	}
}

// One roster per Google account, made once.
func TestARosterPerAccount(t *testing.T) {
	made := map[string]int{}
	a := &accountRosters{New: func(account string) comms.Roster { made[account]++; return fixedRoster{} }}
	for _, acct := range []string{"a@example.com", "b@example.com", "a@example.com", ""} {
		a.For(chatmemory.Chat{ID: "spaces/A", Account: acct})
	}
	if made["a@example.com"] != 1 || made["b@example.com"] != 1 || len(made) != 2 {
		t.Errorf("made %v", made)
	}
}

// revisionAPI is a Google Chat that fails for some accounts.
type revisionAPI struct {
	mu    sync.Mutex
	calls map[string]int
	down  map[string]bool
}

func (f *revisionAPI) ChatRevisions(_ context.Context, account, space string, since time.Time, max int) ([]gchat.Revision, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[account]++
	if f.down[account] {
		return nil, false, errors.New("account signed out")
	}
	return []gchat.Revision{{Name: space + "/messages/1", Sender: "users/1", Text: "now 5",
		Created: since.Add(time.Minute), Updated: since.Add(2 * time.Minute)}}, true, nil
}

// Google Chat is re-read within a budget per account per hour, and one
// account failing, or over its budget, never stops another.
func TestGoogleChatRereadsAreBoundedPerAccount(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, log, pending := testReviser(t, &now)
	api := &revisionAPI{calls: map[string]int{}, down: map[string]bool{"down@example.com": true}}
	limited := &limitedRevisions{API: api, PerHour: 5, Now: func() time.Time { return now }}
	r := &gchat.Rechecker{API: limited, Seen: sources.Seen{Get: func(string, string) (string, bool, error) { return "", false, nil },
		Set: func(string, string, string, time.Duration) error { return nil }}, Reviser: m}
	for i := 0; i < 20; i++ {
		for _, acct := range []string{"down@example.com", "busy@example.com", "ok@example.com"} {
			space := "spaces/A"
			if acct == "busy@example.com" {
				space = fmt.Sprintf("spaces/B%d", i)
			}
			_ = r.Space(context.Background(), acct, space)
		}
	}
	if api.calls["busy@example.com"] != 5 || api.calls["down@example.com"] != 5 || api.calls["ok@example.com"] != 5 {
		t.Errorf("calls %v, want 5 each in an hour", api.calls)
	}
	runPending(pending)
	var okRead bool
	for _, c := range log.chats {
		if c.Account == "ok@example.com" {
			okRead = true
		}
	}
	if !okRead {
		t.Error("a failing account stopped another's re-read")
	}
	now = now.Add(time.Hour)
	_ = r.Space(context.Background(), "busy@example.com", "spaces/C")
	if api.calls["busy@example.com"] != 6 {
		t.Error("the budget is not renewed after an hour")
	}
}

// Google Chat's edits do not say whether their chat is a direct one.
func TestAnEditSaysWhenItsChatMayBeDirect(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, log, pending := testReviser(t, &now)
	in := waEdit
	in.Service, in.Account, in.Chat = "gchat", "ops@acme.example", "spaces/A"
	for _, r := range []comms.Revised{waEdit, in} {
		if err := m.Revise(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	runPending(pending)
	if len(log.chats) != 2 {
		t.Fatalf("read again in %+v", log.chats)
	}
	for _, c := range log.chats {
		if c.MaybeDirect != (c.ID == "spaces/A") {
			t.Errorf("%+v", c)
		}
	}
}
