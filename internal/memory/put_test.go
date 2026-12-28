package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

var ada, bob, zoe = PersonAsker{Login: "ada@example.com", Reach: ReachOrganisation}, PersonAsker{Login: "bob@example.com", Reach: ReachOrganisation},
	PersonAsker{Login: "zoe@example.net", Reach: ReachOrganisation}

func putNote(text string, s Source) MemoryEntry {
	return MemoryEntry{Role: "system", Content: text, Category: "context", Source: s}
}

func (p people) sees(q string, want map[string]string) {
	p.t.Helper()
	for name, who := range map[string]PersonAsker{"ada": ada, "bob": bob, "zoe": zoe, "op": {Login: "op@example.com", Reach: ReachAll}} {
		if got, _ := p.told(q, who); got != want[name] {
			p.t.Errorf("%s: %s is told %q, want %q", q, name, got, want[name])
		}
	}
}

func TestPutAndTakeBack(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	theirs := ChatSource("whatsapp", "main", "9@g.us", "U9", "m1", time.Now())
	// Two notes about one thing, so that they would share a document.
	for trail, x := range map[string]struct {
		text string
		to   For
	}{
		"t1": {"Heron SHARED one.", For{Shared: "acme"}}, "t2": {"Heron SHARED two.", For{Shared: "acme"}},
		"t3": {"Egret BOB and ada.", For{Members: []string{"ada", "bob"}}}, "t4": {"Stork PRIVATE.", For{Operators: true}},
	} {
		for range 2 { // again is once
			if _, err := p.Put(ctx, putNote(x.text, theirs), x.to, Trail{ID: trail, By: "rules"}); err != nil {
				t.Fatal(trail, err)
			}
		}
	}
	p.sees("Heron", map[string]string{"ada": "SHARED", "bob": "SHARED", "op": "SHARED"})
	p.sees("Egret", map[string]string{"ada": "BOB", "bob": "BOB"})
	p.sees("Stork", map[string]string{"op": "PRIVATE"})
	if _, got := p.told("Heron", ada); len(got.Results) != 2 {
		t.Errorf("%d notes, want 2", len(got.Results))
	}
	for trail, n := range map[string]int{"t1": 1, "t3": 2, "t4": 1, "none": 0} {
		if got, err := p.TakeBack(ctx, trail); got != n || err != nil {
			t.Errorf("%s: took %d, %v", trail, got, err)
		}
	}
	p.sees("Egret", nil)
	p.sees("Stork", nil)
	if _, got := p.told("Heron", ada); len(got.Results) != 1 || !strings.Contains(got.Results[0].Entry.Content, "two") {
		t.Errorf("after one was taken back: %+v", got.Results)
	}
	p.sees("Kestrel", map[string]string{"ada": "SHARED ADA", "bob": "SHARED BOB", "zoe": "ELSEWHERE ZOE", "op": "PRIVATE SHARED ELSEWHERE"})
	if _, err := p.Put(ctx, putNote("Heron SHARED one.", theirs), For{Shared: "acme"}, Trail{ID: "t1", By: "rules"}); err != nil {
		t.Fatal(err)
	}
	if _, got := p.told("Heron", ada); len(got.Results) != 2 {
		t.Errorf("put again after it was taken back: %d notes", len(got.Results))
	}
}

func TestWhatIsNotPut(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	p.person("ram.k", "ram.k@example.com", "acme")
	p.person("ram-k", "ram-k@example.com", "acme")
	direct := ChatSource("slack", "work", "D1", "U1", "m1", time.Now())
	flagged := Source{Channel: "slack", Chat: "9@g.us", Direct: true}
	for _, x := range []struct {
		name string
		src  Source
		to   For
		t    Trail
		want error
	}{
		{"no section", Internal("x"), For{Shared: "nowhere"}, Trail{ID: "a"}, ErrNoShared},
		{"nobody", Internal("x"), For{Members: []string{"ada", "eve"}}, Trail{ID: "b"}, ErrNoPlace},
		{"two in one namespace", Internal("x"), For{Members: []string{"ram.k"}}, Trail{ID: "c"}, ErrNoPlace},
		{"no trail", Internal("x"), For{Shared: "acme"}, Trail{}, ErrBadPut},
		{"for nobody", Internal("x"), For{}, Trail{ID: "d"}, ErrBadPut},
		{"for two kinds", Internal("x"), For{Shared: "acme", Operators: true}, Trail{ID: "e"}, ErrBadPut},
		{"a direct chat", direct, For{Shared: "acme"}, Trail{ID: "f", By: "rules"}, ErrDirect},
		{"a direct chat that looks like a group", flagged, For{Shared: "acme"}, Trail{ID: "g", By: "rules"}, ErrDirect},
		{"a word in a session", fleetSaid("bob"), For{Shared: "acme"}, Trail{ID: "h", By: "person: "}, ErrDirect},
	} {
		if _, err := p.Put(ctx, putNote("Plover BOB says so.", x.src), x.to, x.t); !errors.Is(err, x.want) {
			t.Errorf("%s: %v, want %v", x.name, err, x.want)
		}
	}
	p.sees("Plover", nil) // nothing for ada either, whose place was fine
	if _, err := p.Put(ctx, putNote("Plover SHARED now.", direct), For{Shared: "acme"}, Trail{ID: "i", By: "person:op@example.com"}); err != nil {
		t.Fatal(err)
	}
	p.sees("Plover", map[string]string{"ada": "SHARED", "bob": "SHARED", "op": "SHARED"})
}

// KARMAX stopped between the write and its note.
func TestAPutThatWasCutShort(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	e, to, tr := putNote("Heron SHARED one.", Internal("x")), For{Shared: "acme"}, Trail{ID: "t1"}
	if _, err := p.Put(ctx, e, to, tr); err != nil {
		t.Fatal(err)
	}
	c, err := p.db.MemoryCopies("t1")
	if err != nil || len(c) != 1 {
		t.Fatal(c, err)
	}
	c[0].State = store.CopyPutting
	if err := p.db.SaveMemoryCopy(c[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Put(ctx, e, to, tr); err != nil {
		t.Fatal(err)
	}
	if _, got := p.told("Heron", ada); len(got.Results) != 1 {
		t.Errorf("%d notes, want 1", len(got.Results))
	}
}

// The same with GitLoom as the store and the outbox before it.
func TestPutWithGitLoom(t *testing.T) {
	r := newOutRig(t)
	f := NewFactory(t.TempDir(), r.db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns"})
	s, ctx := NewScopes(f, r.db, "test", "acme", zap.NewNop()), context.Background()
	if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
		t.Fatal(err)
	}
	for id, text := range map[string]string{"t1": "Heron one is here.", "t2": "Heron two is here."} {
		if _, err := s.Put(ctx, putNote(text, Internal("x")), For{Shared: "acme"}, Trail{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	holds := func() (one, two bool) {
		if err := f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
		r.st.set(func() {
			for _, text := range r.st.files {
				one, two = one || strings.Contains(text, "Heron one"), two || strings.Contains(text, "Heron two")
			}
		})
		return
	}
	if one, two := holds(); !one || !two {
		t.Fatalf("stored: %v %v", one, two)
	}
	if n, err := s.TakeBack(ctx, "t1"); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if one, two := holds(); one || !two {
		t.Errorf("after one was taken back: %v %v", one, two)
	}
}

func TestWhichPlacesAreTheOrganisations(t *testing.T) {
	places := []OrgSource{{Boundary: "acme", Repo: "acme/web"}, {Boundary: "acme", Channel: "slack", Chat: "C1"}, {Boundary: "acme", Channel: "slack"}}
	for _, x := range []struct {
		name, want string
		s          Source
	}{
		{"the repo", "acme", Source{Channel: "github", Refs: []string{"pr:Acme/web#12"}}},
		{"another repo", "", Source{Channel: "github", Refs: []string{"pr:acme/web2#12"}}},
		{"the repo, named in a chat", "", Source{Channel: "slack", Chat: "C2", Group: true, Refs: []string{"pr:acme/web#12"}}},
		{"the chat", "acme", Source{Channel: "slack", Chat: "C1", Group: true}},
		{"the chat, not known to be of several", "", Source{Channel: "slack", Chat: "C1"}},
		{"a direct chat of that name", "", Source{Channel: "slack", Chat: "C1", Group: true, Direct: true}},
		{"of another boundary", "", Source{Channel: "slack", Chat: "C1", Group: true, Boundary: "other"}},
		{"nowhere", "", Source{}},
	} {
		if got := SharedBy(places, x.s); got != x.want {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
	}
}
