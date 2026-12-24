package runtime

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"go.uber.org/zap"
)

type poisoned struct {
	rereadLog
	bad  string
	hook func()
}

func (p *poisoned) Again(ctx context.Context, c chatmemory.Chat, ms ...chatmemory.Message) error {
	if c.ID == p.bad {
		if p.hook != nil {
			h := p.hook
			p.hook = nil
			h()
		}
		return errors.New("model refuses")
	}
	return p.rereadLog.Again(ctx, c, ms...)
}

// 501 edits in one chat: how many are read?
func TestZOneBusyChat(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, log, pending := testReviser(t, &now)
	m.Store = testStore(t)
	for i := 0; i <= reviseHeld; i++ {
		e := waEdit
		e.MessageID = fmt.Sprintf("M%d", i)
		if err := m.Revise(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	rows, _ := m.Store.KVList(heldEditsGroup)
	runPending(pending)
	n := 0
	for _, a := range log.again {
		n += len(a)
	}
	t.Logf("501 edits of one chat: kept %d, read %d", len(rows), n)
}

// A chat that always fails: budget used, wait of a healthy chat.
func TestZPoisonedChatBudget(t *testing.T) {
	bothOn(t)
	for _, bad := range []int{1, 3} {
		now := time.Now()
		m, _, pending := testReviser(t, &now)
		p := &poisoned{}
		m.Attach("whatsapp", p)
		fail := map[string]bool{}
		for i := 0; i < bad; i++ {
			fail[fmt.Sprintf("bad%d@g.us", i)] = true
		}
		w := &failSet{fail: fail}
		m.Attach("whatsapp", w)
		for c := range fail {
			e := waEdit
			e.Chat = c
			_ = m.Revise(context.Background(), e)
		}
		for i := 0; i < 40; i++ {
			now = now.Add(time.Minute)
			runPending(pending)
		}
		start := now
		good := waEdit
		good.Chat = "good@g.us"
		_ = m.Revise(context.Background(), good)
		for i := 0; i < 600 && len(w.again) == 0; i++ {
			now = now.Add(time.Minute)
			runPending(pending)
		}
		t.Logf("%d failing chats: tries %d, healthy chat read after %s (read=%v)", bad, w.tries, now.Sub(start), len(w.again) > 0)
	}
}

type failSet struct {
	rereadLog
	fail  map[string]bool
	tries int
}

func (f *failSet) Again(ctx context.Context, c chatmemory.Chat, ms ...chatmemory.Message) error {
	if f.fail[c.ID] {
		f.tries++
		return errors.New("model refuses")
	}
	return f.rereadLog.Again(ctx, c, ms...)
}

// Deleted while read, and another flush begins before the read fails.
func TestZGoneForgottenByAnotherFlush(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, _, _ := testReviser(t, &now)
	m.Store = testStore(t)
	p := &poisoned{bad: waEdit.Chat}
	m.Attach("whatsapp", p)
	_ = m.Revise(context.Background(), waEdit)
	p.hook = func() {
		d := waEdit
		d.Kind = "deleted"
		_ = m.Revise(context.Background(), d)
		m.Flush(context.Background()) // the next timer, while this read runs
	}
	m.Flush(context.Background())
	m.mu.Lock()
	n := m.count
	m.mu.Unlock()
	t.Logf("a deleted message held again after its failed read: %d", n)
	_ = zap.NewNop
}
