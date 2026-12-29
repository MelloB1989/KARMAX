package memory

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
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
	// The old path files no new note at the new place.
	if got := r.save(about("Omar Haddad", "Omar Haddad moved to the Pune office.")); got != old {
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
	var rows int
	if err := r.db.DB().QueryRow(`SELECT COUNT(*) FROM memory_outbox WHERE path = ? AND entry LIKE '%heads delivery%'`, to).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("%d rows queued for one fact (%v)", rows, err)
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

func (r *peopleRig) moveAll(from, to string, only []string) {
	r.t.Helper()
	ctx := context.Background()
	for range 8 {
		got, err := r.m.Move(ctx, from, to, only)
		if err != nil {
			r.t.Fatal(err)
		}
		r.t.Logf("%s -> %s: %s %q; docs %q", from, to, got.Step, got.Facts, r.docs())
		if got.Step == MoveDone {
			return
		}
		if err := r.f.FlushOutbox(ctx); err != nil {
			r.t.Fatal(err)
		}
	}
	rows, err := r.db.DB().Query(`SELECT path, status, attempts, reason, next_at - created_at FROM memory_outbox WHERE status <> 'saved'`)
	if err != nil {
		r.t.Fatal(err)
	}
	for rows.Next() {
		var p, s, e string
		var a, n int
		_ = rows.Scan(&p, &s, &a, &e, &n)
		r.t.Logf("row %s %s attempts %d err %q next +%dms", p, s, a, e, n)
	}
	for _, l := range r.log.All() {
		r.t.Logf("log %s %v", l.Message, l.ContextMap())
	}
	r.t.Fatal("the move never ended")
}

const r10To = "facts/people/omar-haddad/profile.md"

func r10Moved(t *testing.T) (*peopleRig, string) {
	r := newPeopleRig(t, PeopleDirsOff)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	old := "facts/people/omar.md"
	r.st.mu.Lock()
	r.st.docs[r10To] = endDoc{content: "Omar Haddad was at Contoso before.\n\n## 2026-12-01 — Omar Haddad speaks Tamil\n\nOmar Haddad speaks Tamil.", from: time.Now()}
	r.st.docs[old] = endDoc{content: "Omar Haddad heads delivery at Fabrikam.", from: time.Now()}
	r.st.mu.Unlock()
	r.moveAll(old, r10To, nil)
	if d := r.docs()[r10To]; !strings.Contains(d, "Contoso before") || !strings.Contains(d, "heads delivery") {
		t.Fatalf("setup: %q", d)
	}
	return r, old
}

// Forgetting the one note that was at the old path must not take the rest of
// the person's page with it.
func TestR10ForgetByTheOldPathTakesOnlyItsNote(t *testing.T) {
	r, old := r10Moved(t)
	err := r.m.Forget(WithEveryMemory(context.Background()), old)
	if e := r.f.FlushOutbox(context.Background()); e != nil {
		t.Fatal(e)
	}
	if d := r.docs()[r10To]; !strings.Contains(d, "Contoso before") {
		t.Fatalf("forget of %s (%v) left of the person's page: %q", old, err, d)
	}
}

func TestR10CorrectByTheOldPathReachesTheNote(t *testing.T) {
	r, old := r10Moved(t)
	_, err := r.m.Correct(WithEveryMemory(context.Background()), old, "Omar Haddad heads support at Fabrikam.")
	if err != nil {
		e, lerr := r.m.load(context.Background(), old)
		t.Fatalf("correct by the old path: %v (though a load of it finds one: %v %v)", err, e != nil, lerr)
	}
}

// A section moved by itself: its old handle must not become the whole new file,
// and an undo must give it back.
func TestR10ASectionsOldHandleIsNotTheWholeFile(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	sec := "facts/projects/apollo.md#omar-heads-delivery"
	if err := r.db.AliasMemoryPath(sec, r10To, time.Now()); err != nil {
		t.Fatal(err)
	}
	// what an undo of that line does first
	if err := r.db.DropMemoryPathAlias("facts/projects/apollo.md"); err != nil {
		t.Fatal(err)
	}
	if to, _ := r.db.MovedMemoryPath(sec); to == r10To {
		t.Fatalf("after the undo the section still reads %s, the whole page", to)
	}
}

// Notes told in a chat stay readable there after a move, and after its undo.
func TestR10AMoveKeepsWhoMayRead(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	r.f.UseScopes(ScopesOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	h := "15550001111@s.whatsapp.net"
	old := r.save(fromChat(about("Omar Haddad", "Omar Haddad goes by Omar bhai at work."), "whatsapp", h))
	omar := ChatSource("whatsapp", "", h, h, "m9", time.Now()).Asker()
	ctx := context.Background()
	if e, err := r.m.As(omar).Load(ctx, old); err != nil || e == nil {
		t.Fatalf("setup: Omar cannot read what Omar said: %v %v", e, err)
	}
	r.moveAll(old, r10To, nil)
	if e, err := r.m.As(omar).Load(ctx, r10To); err != nil || e == nil {
		t.Errorf("after the move Omar may not read what Omar said (%v)", err)
	}
}

// Once facts/people/omar.md was moved to Omar Haddad, a note about "Omar",
// whom nobody could tell, must not land on Omar Haddad's page.
func TestR10AMovedFirstNameFileDoesNotNameThePersonForEver(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.person("khan", "Omar Khan", nil, "whatsapp:15550003333@s.whatsapp.net")
	old := r.save(about("Omar", "Omar heads delivery at Fabrikam."))
	if old != "facts/people/omar.md" {
		t.Fatal(old)
	}
	r.moveAll(old, r10To, nil)
	if got := r.save(about("Omar", "Omar failed the audit at Contoso.")); strings.HasPrefix(got, "facts/people/omar-haddad/") {
		t.Fatalf("a note about an Omar nobody could tell went to %s", got)
	}
}

func TestR10AMoveKeepsTheMetadataLine(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	r.save(about("Omar Haddad", "Omar Haddad heads delivery at Fabrikam."))
	old := r.save(about("Omar Haddad", "Omar Haddad prefers calls after 10."))
	r.st.mu.Lock()
	d := r.st.docs[old]
	i := strings.Index(d.content, "## ")
	j := i + strings.Index(d.content[i:], "\n")
	d.content = d.content[:j] + "\n<!-- fact kind=preference -->" + d.content[j:]
	r.st.docs[old] = d
	r.st.mu.Unlock()
	r.moveAll(old, r10To, nil)
	if d := r.docs()[r10To]; !strings.Contains(d, "kind=preference") {
		t.Fatalf("the metadata line is gone: %q", d)
	}
}

// A correction by the old path changes that note alone, and the old path goes
// on standing for it.
func TestACorrectionByTheOldPathChangesOnlyItsNote(t *testing.T) {
	r, old := r10Moved(t)
	ctx := context.Background()
	if _, err := r.m.Correct(WithEveryMemory(ctx), old, "Omar Haddad heads support at Fabrikam."); err != nil {
		t.Fatal(err)
	}
	if err := r.f.FlushOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	d := r.docs()[r10To]
	if !strings.Contains(d, "heads support") || strings.Contains(d, "heads delivery") || !strings.Contains(d, "Contoso before") || !strings.Contains(d, "speaks Tamil") {
		t.Fatalf("%q", d)
	}
	e, err := r.m.Load(ctx, old)
	if err != nil || e == nil || !strings.Contains(e.Content, "heads support") || strings.Contains(e.Content, "Contoso") {
		t.Fatalf("the old path reads %+v %v", e, err)
	}
}

// An undo gives back who may read a fact and its metadata line.
func TestAnUndoRestoresWhoMayReadAndTheMetadata(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	r.f.UseScopes(ScopesOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	h := "15550001111@s.whatsapp.net"
	r.save(fromChat(about("Omar Haddad", "Omar Haddad goes by Omar bhai at work."), "whatsapp", h))
	old := r.save(fromChat(about("Omar Haddad", "Omar Haddad prefers calls after 10."), "whatsapp", h))
	r.st.mu.Lock()
	d := r.st.docs[old]
	i := strings.Index(d.content, "## ")
	j := i + strings.Index(d.content[i:], "\n")
	d.content = d.content[:j] + "\n<!-- fact kind=preference -->" + d.content[j:]
	r.st.docs[old] = d
	r.st.mu.Unlock()
	ctx := context.Background()
	facts, err := r.m.Holds(ctx, old, nil)
	if err != nil || len(facts) != 2 {
		t.Fatalf("%q %v", facts, err)
	}
	r.moveAll(old, r10To, nil)
	r.moveAll(r10To, old, facts)
	if d := r.docs()[old]; !strings.Contains(d, "kind=preference") || !strings.Contains(d, "Omar bhai") {
		t.Fatalf("%q", d)
	}
	omar := ChatSource("whatsapp", "", h, h, "m9", time.Now()).Asker()
	if e, err := r.m.As(omar).Load(ctx, old); err != nil || e == nil || !strings.Contains(e.Content, "Omar bhai") || !strings.Contains(e.Content, "after 10") {
		t.Fatalf("after the undo Omar reads %+v %v", e, err)
	}
	if to, _ := r.db.MovedMemoryPath(old); to != old {
		t.Fatalf("the old path still reads %s", to)
	}
}

// Another write waiting for the new place does not stand for the move's own.
func TestAMoveSaysQueuedOnlyForItsOwnFacts(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	ctx := context.Background()
	old := r.save(about("Omar Haddad", "Omar Haddad heads delivery at Fabrikam."))
	other := about("Omar Haddad", "Omar Haddad speaks Tamil.")
	other.Person, other.Part = "omar-haddad", PartProfile
	if _, err := r.m.Save(ctx, other); err != nil {
		t.Fatal(err)
	}
	got, err := r.m.Move(ctx, old, r10To, nil)
	if err != nil || got.Step != MoveQueued {
		t.Fatalf("%+v %v", got, err)
	}
	if n, err := r.db.PendingMemoryOutbox("agent", r10To); err != nil || n != 2 {
		t.Fatalf("%d writes wait for the new place, want the move's too (%v)", n, err)
	}
}
