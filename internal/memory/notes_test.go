package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work/worktest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func expiring(text string, until time.Time, s Source) MemoryEntry {
	e := fact("kestrel", text)
	e.ExpiresAt, e.Source = &until, s
	return e
}

func TestAnExpiringMemoryIsANote(t *testing.T) {
	ctx := context.Background()
	for name, m := range map[string]*Manager{"remote": newOutRig(t).m, "local": localManager(t)} {
		t.Run(name, func(t *testing.T) {
			e, clock := worktest.New(t)
			until := clock.Now().Add(48 * time.Hour)
			if _, err := m.AddNote(ctx, expiring("Kestrel is frozen this week.", until, chatSource("A"))); !errors.Is(err, ErrNotesOff) {
				t.Fatalf("with notes off: %v", err)
			}
			m.notes = e
			n, err := m.AddNote(ctx, expiring("[context][low] Kestrel is frozen this week.", until, chatSource("A")))
			if err != nil || n.Text != "Kestrel is frozen this week." || n.Audience != chatSource("A").Audience {
				t.Fatalf("%+v, %v", n, err)
			}
			found := func(q string) bool {
				res, err := m.SearchSemantic(q, 5)
				if err != nil {
					t.Fatal(err)
				}
				return len(res) == 1 && res[0].Entry.ID == n.ID && strings.Contains(res[0].Entry.Content, "until")
			}
			if !found("is Kestrel frozen") {
				t.Error("a search does not cover the note")
			}
			if found("lunch on Tuesday") {
				t.Error("a note answers what it has nothing to do with")
			}
			m.scopes = ScopesOn
			for chat, want := range map[string]int{"A": 1, "B": 0} {
				got, err := m.Recall(ctx, Query{Text: "Kestrel frozen", TopK: 5}, chatSource(chat).Asker())
				if err != nil || len(got.Results) != want {
					t.Errorf("chat %s is told %d notes, want %d (%v)", chat, len(got.Results), want, err)
				}
			}
			clock.Add(72 * time.Hour)
			if found("is Kestrel frozen") {
				t.Error("still recalled after it expired")
			}
		})
	}
}

func TestAnExpiryIsNeverDroppedSilently(t *testing.T) {
	until := time.Now().Add(48 * time.Hour)
	for _, on := range []bool{true, false} {
		for category, lost := range map[string]bool{"context": true, "task": false} {
			r := newOutRig(t)
			r.restart(on)
			core, logs := observer.New(zap.WarnLevel)
			r.m.log = zap.New(core)
			e := expiring("Kestrel is frozen this week.", until, Internal("test"))
			e.Category = category
			got, err := r.m.Save(context.Background(), e)
			if err != nil || got.ExpiryLost != lost || (logs.FilterMessageSnippet("expiry").Len() > 0) != lost {
				t.Errorf("outbox %v, %s: %+v, %v, %d warnings", on, category, got, err, logs.Len())
			}
		}
	}
	m := localManager(t)
	if got, err := m.Save(context.Background(), expiring("Kestrel is frozen.", until, Internal("test"))); err != nil || got.ExpiryLost {
		t.Errorf("the local store keeps it: %+v, %v", got, err)
	}
}

func TestForgettingANote(t *testing.T) {
	ctx := context.Background()
	e, clock := worktest.New(t)
	m := newOutRig(t).m
	m.notes = e
	n, err := m.AddNote(ctx, expiring("Kestrel is frozen this week.", clock.Now().Add(time.Hour), Source{}))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := m.ForgetFact(WithEveryMemory(ctx), n.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if res, _ := m.SearchSemantic("Kestrel frozen", 5); len(res) != 0 {
		t.Errorf("still recalled: %+v", res)
	}
	if err := m.Forget(WithEveryMemory(context.Background()), "n_nothing"); !errors.Is(err, ErrNotStored) {
		t.Errorf("a note that is not there: %v", err)
	}
}

func TestANoteHoldsNoSecret(t *testing.T) {
	e, clock := worktest.New(t)
	m := localManager(t)
	m.notes = e
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	n, err := m.AddNote(context.Background(), expiring("This week's token is "+secret+".", clock.Now().Add(time.Hour), Source{}))
	if err != nil || strings.Contains(n.Text, secret) {
		t.Errorf("%q, %v", n.Text, err)
	}
}
