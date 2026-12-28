package memory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// recorded adds a record to every fact at a place.
func (p people) recorded(ns, path, text string, s Source) {
	p.t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		p.t.Fatal(err)
	}
	var rows []store.MemorySourceRow
	for _, f := range factsIn(text) {
		rows = append(rows, store.MemorySourceRow{ID: "later-" + path + f, Namespace: ns, Doc: docKey(ns, path), Fact: f, Audience: s.audience(), Source: string(raw), At: 1})
	}
	if err := p.db.AddMemorySources(rows); err != nil {
		p.t.Fatal(err)
	}
}

// A record that says less than it seems to does not list a note.
func TestWhatIsNotForAllIsNotListed(t *testing.T) {
	chat := func(channel, id string) Source { return ChatSource(channel, "work", id, "U1", "m", time.Now()) }
	known, note := Internal("correction"), "Merlin deploys on Friday."
	for name, e := range map[string]MemoryEntry{
		"two chats made one, long ago":     {Content: note, Source: Source{Channel: "slack", Account: "work", Audience: AudienceOperator, At: time.Now()}},
		"moved without a record":           {Content: note, Source: Internal("memory-move")},
		"imported":                         {Content: note, Source: Internal("memingest")},
		"said in the app":                  {Content: note, Source: Internal("app")},
		"said by voice":                    {Content: note, Source: Internal("voice")},
		"written by a loop":                {Content: note, Source: Internal("digest")},
		"written at a timer":               {Content: note, Source: Source{Channel: "timer.fired", Audience: AudienceOperator, At: time.Now()}},
		"moved, made one with a known":     {Content: note, Source: Narrowest(Internal("memory-move"), known)},
		"the app's, made one with a known": {Content: note, Source: Narrowest(known, Internal("app"))},
		"a direct chat's, with a known":    {Content: note, Source: Narrowest(known, chat("slack", "D1"))},
		"about a person":                   {Content: note, Category: "relationship", Source: known},
		"what the operator likes":          {Content: note, Category: "preference", Source: known},
		"what may be a password":           {Content: "Merlin deploys with password: hunter2", Source: known},
	} {
		t.Run(name, func(t *testing.T) {
			p := somePeople(t)
			e.Role = "system"
			if e.Category == "" {
				e.Category = "context"
			}
			if err := p.Global().Write(e); err != nil {
				t.Fatal(err)
			}
			if got := p.propose(&wordJudge{}, 0, false); len(got.Lines) != 0 {
				t.Errorf("listed: %+v", got.Lines)
			}
		})
	}
	for name, s := range map[string]Source{
		"typed as a correction":   known,
		"an open channel's":       func() Source { s := chat("slack", "C1"); s.OpenTo = "acme"; return s }(),
		"a group's":               chat("whatsapp", "1@g.us"),
		"two groups' made one":    Narrowest(chat("whatsapp", "1@g.us"), chat("whatsapp", "2@g.us")),
		"a group's and a typed":   Narrowest(chat("whatsapp", "1@g.us"), known),
		"two groups' and a typed": Narrowest(chat("whatsapp", "1@g.us"), chat("whatsapp", "2@g.us"), known),
	} {
		t.Run(name, func(t *testing.T) {
			p := somePeople(t)
			p.write(p.Global(), note, s)
			if got := p.propose(&wordJudge{}, 0, false); len(got.Lines) != 1 {
				t.Errorf("not listed: %+v", got)
			}
		})
	}
}

// A copy goes when a record that is found later says that its note is from a
// direct chat.
func TestACopyGoesWhenItsNoteIsKnownToBeADirectChats(t *testing.T) {
	p := somePeople(t)
	g := p.Global()
	p.write(g, "Merlin deploys on Friday.", Internal("correction"))
	l := p.open("list")[0]
	p.recorded(g.namespace, l.ID, l.Text, ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
	if _, told := p.told("Merlin", ada); len(told.Results) != 0 {
		t.Errorf("ada is told: %+v", told.Results)
	}
	if s := p.state(l.ID); s != store.CopyTaken {
		t.Errorf("the copy is %s", s)
	}
}

// movedNote is a note in GitLoom that was opened, and then moved.
func movedNote(t *testing.T, to string) (people, OpenLine) {
	t.Helper()
	r := newOutRig(t)
	start := func() (*ManagerFactory, people) {
		f := NewFactory(t.TempDir(), r.db, zap.NewNop())
		t.Cleanup(f.StopAll)
		f.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns", PrimaryLocal: "acme"})
		s := NewScopes(f, r.db, "test", "acme", zap.NewNop())
		if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
			t.Fatal(err)
		}
		return f, people{s, t, r.db}
	}
	f, p := start()
	ctx := context.Background()
	if err := p.Global().Write(MemoryEntry{Role: "system", Content: "Merlin deploys on Friday.", Category: "context", Tags: []string{"merlin"}, Source: Internal("correction")}); err != nil {
		t.Fatal(err)
	}
	if err := f.FlushOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	l := p.open("list")[0]
	if err := f.FlushOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	moved := 0
	r.st.set(func() {
		for path, text := range r.st.files {
			if path == l.ID || strings.HasSuffix(path, "/"+l.ID) {
				delete(r.st.files, path)
				r.st.files[strings.TrimSuffix(path, l.ID)+to] = text
				moved++
			}
		}
	})
	if moved != 1 {
		t.Fatalf("%d files are %s", moved, l.ID)
	}
	if err := r.db.AliasMemoryPath(l.ID, to, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.db.RecordMovedFacts(l.ID, to, factsIn(l.Text)); err != nil {
		t.Fatal(err)
	}
	// The first still has what it wrote at the old place in mind.
	_, p = start()
	p.recorded(p.Global().namespace, to, l.Text, Internal("correction"))
	return p, l
}

func TestACopyGoesWhenItsNoteIsMovedToAPerson(t *testing.T) {
	p, l := movedNote(t, "facts/people/bob/facts.md")
	if err := p.Global().followAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := p.state(l.ID); s != store.CopyTaken {
		t.Errorf("the copy is %s", s)
	}
}

func TestAMovedNoteIsClosedByTheIDItHasNow(t *testing.T) {
	p, l := movedNote(t, "facts/context/osprey.md")
	if err := p.Global().followAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := p.state(l.ID); s != store.CopyThere {
		t.Fatalf("moved to another subject, the copy is %s", s)
	}
	if n, err := p.Close(context.Background(), "acme", "", []string{"facts/context/osprey.md"}); n != 1 || err != nil {
		t.Errorf("closed %d, %v", n, err)
	}
}

func TestClosingWhatIsNotOpenIsAnError(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	p.write(p.Global(), "Merlin deploys on Friday.", Internal("correction"))
	p.write(p.Global(), "Osprey deploys on Monday.", Internal("correction"))
	l := p.open("list")
	for name, c := range map[string]struct {
		list string
		ids  []string
		n    int
	}{
		"a list that was cut since":    {ListID("list", l[:1]), nil, 0},
		"no such list":                 {"other", nil, 0},
		"an id that is not open":       {"", []string{"none"}, 0},
		"one that is, one that is not": {"", []string{"none", l[0].ID}, 1},
	} {
		n, err := p.Close(ctx, "acme", c.list, c.ids)
		if n != c.n || err == nil || !strings.Contains(err.Error(), ListID("list", l)) {
			t.Errorf("%s: %d %v", name, n, err)
		}
	}
}
