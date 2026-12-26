package memory

import (
	"context"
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
	step, to, err := r.m.Move(ctx, old, "omar-haddad", PartProfile)
	if err != nil || step != MoveQueued || to != "facts/people/omar-haddad/profile.md" {
		t.Fatalf("%s %s %v", step, to, err)
	}
	if _, ok := r.docs()[old]; !ok {
		t.Fatal("the old place went before the new one was seen")
	}
	if err := r.f.FlushOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	if step, _, err = r.m.Move(ctx, old, "omar-haddad", PartProfile); err != nil || step != MoveDone {
		t.Fatalf("%s %v", step, err)
	}
	if err := r.f.FlushOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	docs := r.docs()
	if d, ok := docs[old]; ok && strings.TrimSpace(d) != "" {
		t.Fatalf("the old place holds %q", d)
	}
	if n := docs[to]; !strings.Contains(n, "heads delivery") || !strings.Contains(n, "calls after 10") {
		t.Fatalf("the new place holds %q", n)
	}
	// Again: nothing more to do.
	if step, _, err = r.m.Move(ctx, old, "omar-haddad", PartProfile); err != nil || step != MoveDone {
		t.Fatalf("%s %v", step, err)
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
