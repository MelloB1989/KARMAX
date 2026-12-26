package memory

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// A flat file moves to a person's folder through the outbox, the new place
// first; the old path then reads the new one, and a write meant for it goes
// there too.
func TestAMoveSeesTheNewPlaceBeforeItRemovesTheOld(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	old := r.save(about("Omar Haddad", "Omar Haddad heads delivery at Fabrikam."))
	r.save(about("Omar Haddad", "Omar Haddad prefers calls after 10."))
	if old != "facts/people/omar-haddad.md" {
		t.Fatal(old)
	}
	ctx := context.Background()
	to := "facts/people/omar-haddad/profile.md"
	steps := []MoveStep{}
	for range 6 {
		got, err := r.m.Move(ctx, old, to, nil)
		if err != nil {
			t.Fatal(err)
		}
		steps = append(steps, got.Step)
		if got.Step == MoveQueued {
			if _, ok := r.docs()[old]; !ok {
				t.Fatal("the old place went before the new one was seen")
			}
		}
		if got.Step == MoveDone {
			break
		}
		if err := r.f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(steps, []MoveStep{MoveQueued, MoveRemoving, MoveDone}) {
		t.Fatalf("steps %v", steps)
	}
	docs := r.docs()
	if d, ok := docs[old]; ok && strings.TrimSpace(d) != "" {
		t.Fatalf("the old place holds %q", d)
	}
	if n := docs[to]; !strings.Contains(n, "heads delivery") || !strings.Contains(n, "calls after 10") {
		t.Fatalf("the new place holds %q", n)
	}
	// Again: nothing more to do.
	if got, err := r.m.Move(ctx, old, to, nil); err != nil || got.Step != MoveDone {
		t.Fatalf("%v %v", got, err)
	}
	// The old path reads the new one.
	if e, err := r.m.load(ctx, old); err != nil || e == nil || e.ID != to {
		t.Fatalf("%+v %v", e, err)
	}
	// A write still filed by the old rule goes to the new place.
	if got := r.save(about("Omar Haddad", "Omar Haddad moved to the Pune office.")); got != to {
		t.Fatalf("went to %s", got)
	}
}

// A move called again before the outbox sent queues nothing twice; an undo
// takes back only the facts that moved.
func TestAMoveResumesAndUndoesOnlyWhatMoved(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	ctx := context.Background()
	old := r.save(about("Omar Haddad", "Omar Haddad heads delivery at Fabrikam."))
	to := "facts/people/omar-haddad/profile.md"
	r.save(MemoryEntry{ID: to, Content: "Omar Haddad was at Contoso before.", Category: "relationship", Tags: []string{"Omar Haddad"}, Person: "omar-haddad", Part: PartProfile})
	if err := r.f.FlushOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := r.m.Move(ctx, old, to, nil)
	if err != nil || first.Step != MoveQueued {
		t.Fatalf("%v %v", first, err)
	}
	again, err := r.m.Move(ctx, old, to, nil)
	if err != nil || again.Step != MoveQueued {
		t.Fatalf("%v %v", again, err)
	}
	if n, _ := r.db.PendingMemoryOutbox("agent", to); n != 1 {
		t.Fatalf("%d rows queued for one fact", n)
	}
	for range 4 {
		if err := r.f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := r.m.Move(ctx, old, to, nil); err != nil {
			t.Fatal(err)
		} else if got.Step == MoveDone {
			break
		}
	}
	// Undo: the moved fact goes back; what was there before stays.
	for range 4 {
		got, err := r.m.Move(ctx, to, old, first.Facts)
		if err != nil {
			t.Fatal(err)
		}
		if got.Step == MoveDone {
			break
		}
		if err := r.f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if back, _ := r.db.MovedMemoryPath(old); back != old {
		t.Fatalf("after the undo %s reads %s", old, back)
	}
	docs := r.docs()
	if !strings.Contains(docs[old], "heads delivery") || strings.Contains(docs[to], "heads delivery") || !strings.Contains(docs[to], "Contoso before") {
		t.Fatalf("old %q new %q", docs[old], docs[to])
	}
}
