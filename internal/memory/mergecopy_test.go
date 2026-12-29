package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// What wordJudge takes for the organisation's.
const (
	openOne = "The heron server deploys from the shared drive"
	openTwo = "The heron server deploys from the shared drive for engineers"
	openNew = "The heron server for engineers deploys from the shared drive"
)

// mergeCopies is a memory with a shared section whose two notes, at handles, are
// open: in the local store, or in GitLoom, each alone in its document.
func mergeCopies(t *testing.T, remote bool) (p people, handles []string, flush func()) {
	t.Helper()
	for _, k := range []string{"KARMAX_MEMORY_FACTS", "KARMAX_MEMORY_RECONCILE", "KARMAX_MEMORY_CAPTURE", "KARMAX_MEMORY_PEOPLE_DIRS"} {
		t.Setenv(k, "")
	}
	t.Setenv("KARMAX_MEMORY_OUTBOX", "1")
	if !remote {
		p, flush = somePeople(t), func() {}
		for _, text := range []string{openOne, openTwo} {
			p.write(p.Global(), text, Correction())
		}
	} else {
		r := newOutRig(t)
		files := map[string]string{"facts/context/heron.md": openOne, "facts/projects/heron.md": openTwo}
		r.st.files = files
		f := NewFactory(t.TempDir(), r.db, zap.NewNop())
		t.Cleanup(f.StopAll)
		f.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns", PrimaryLocal: "acme"})
		s := NewScopes(f, r.db, "test", "acme", zap.NewNop())
		if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
			t.Fatal(err)
		}
		p = people{s, t, r.db}
		for path, text := range files {
			p.Global().recordSource(path, text, Correction())
		}
		flush = func() {
			t.Helper()
			for range 4 { // a removal waits for what takes its place
				if err := f.FlushOutbox(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	lines := p.open("list")
	flush()
	for _, want := range []string{openOne, openTwo} {
		for _, l := range lines {
			if l.Text == want {
				handles = append(handles, l.ID)
			}
		}
	}
	if len(handles) != 2 {
		t.Fatalf("listed: %+v", lines)
	}
	return p, handles, flush
}

func (p people) mergeHeron(run string, handles []string) []MergeNote {
	p.t.Helper()
	ctx, g := context.Background(), p.Global()
	notes, err := g.MergeNotes(ctx, handles)
	if err != nil || len(notes) != 2 || notes[0].Hold+notes[1].Hold != "" {
		p.t.Fatalf("%+v %v", notes, err)
	}
	e := mergedEntry(openNew)
	e.Source, e.File = Narrowest(notes[0].Source, notes[1].Source), notes[0].File
	if _, err := g.MergeNow(WithEveryMemory(ctx), run, notes, e); err != nil {
		p.t.Fatal(err)
	}
	return notes
}

func (p people) undoHeron(run string) {
	p.t.Helper()
	got, err := p.Global().UndoMerges(WithEveryMemory(context.Background()), run)
	if err != nil || len(got) != 1 || got[0].Why != "" {
		p.t.Fatalf("%+v %v", got, err)
	}
}

func (p people) listed() (texts []string) {
	p.t.Helper()
	for _, l := range p.propose(&wordJudge{}, 0, false).Lines {
		if strings.Contains(l.Text, "heron") {
			texts = append(texts, l.Text)
		}
	}
	return
}

// The copies of notes that were merged go, and so does the merged note's when
// the merge is undone. What stands then is listed again, and never open by itself.
func TestTheCopiesOfMergedNotes(t *testing.T) {
	for name, remote := range map[string]bool{"local": false, "GitLoom": true} {
		t.Run(name, func(t *testing.T) {
			p, handles, flush := mergeCopies(t, remote)
			p.mergeHeron("run-1", handles)
			for _, h := range handles {
				if s := p.state(h); s != store.CopyTaken {
					t.Errorf("merged: the copy of %s is %s", h, s)
				}
			}
			flush()
			if got := p.listed(); len(got) != 1 || !strings.Contains(got[0], openNew) {
				t.Fatalf("listed after the merge: %q", got)
			}
			p.open("list-2")
			flush()
			open := func() (n int) {
				t.Helper()
				all, err := p.db.MemoryCopies("")
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range all {
					if isOpening(c) && c.State == store.CopyThere && strings.Contains(c.List, "list-2") {
						n++
					}
				}
				return
			}
			if open() == 0 {
				t.Fatal("the merged note is not open")
			}
			p.undoHeron("run-1")
			if n := open(); n != 0 {
				t.Errorf("undone: %d copies of the merged note are open", n)
			}
			flush()
			if got := p.listed(); len(got) != 2 {
				t.Errorf("listed after the undo: %q", got)
			}
		})
	}
}

// What a direct chat said is not opened by a merge with what may be, nor by
// the undo of it.
func TestAMergeWithADirectChatsNoteIsNotOpened(t *testing.T) {
	p := somePeople(t)
	g := p.Global()
	for text, s := range map[string]Source{openOne: Correction(), openTwo: directChat()} {
		p.write(g, text, s)
	}
	handles := make([]string, 2)
	rows, err := g.As(TheOperator).FindRows(context.Background(), "heron", 5)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%+v %v", rows, err)
	}
	for _, r := range rows {
		if r.Content == openOne {
			handles[0] = r.ID
		} else {
			handles[1] = r.ID
		}
	}
	p.mergeHeron("run-1", handles)
	if got := p.listed(); len(got) != 0 {
		t.Errorf("listed after the merge: %q", got)
	}
	p.undoHeron("run-1")
	if got := p.listed(); len(got) != 1 || !SameFact(got[0], openOne) {
		t.Errorf("listed after the undo: %q", got)
	}
}

// A merge from before a direct chat's record had a name of its own is undone
// whole; one that another chat has told since stays.
func TestAnUndoKnowsTheOlderNameOfADirectRecord(t *testing.T) {
	for name, x := range map[string]struct {
		by   Source
		left bool
	}{"its own": {directChat(), false}, "told since": {Correction(), true}} {
		t.Run(name, func(t *testing.T) {
			p := somePeople(t)
			g := p.Global()
			for _, text := range []string{openOne, openTwo} {
				p.write(g, text, directChat())
			}
			rows, err := g.As(TheOperator).FindRows(context.Background(), "heron", 5)
			if err != nil || len(rows) != 2 {
				t.Fatalf("%+v %v", rows, err)
			}
			notes := p.mergeHeron("run-1", []string{rows[0].ID, rows[1].ID})
			rows, err = g.As(TheOperator).FindRows(context.Background(), "heron", 5)
			if err != nil || len(rows) != 1 {
				t.Fatalf("%+v %v", rows, err)
			}
			doc, src := docKey(g.namespace, rows[0].ID), Narrowest(notes[0].Source, notes[1].Source)
			all, err := p.db.MemorySources([]string{doc})
			if err != nil || len(all) != 1 {
				t.Fatalf("%+v %v", all, err)
			}
			if err := p.db.DropMemorySources([]string{all[0].ID}); err != nil {
				t.Fatal(err)
			}
			old := sourceRows(g.namespace, rows[0].ID, openNew, x.by, time.Now())[0]
			old.ID = sourceID(doc, old.Fact, src.audience(), src.Boundary, "")
			if err := p.db.AddMemorySources([]store.MemorySourceRow{old}); err != nil {
				t.Fatal(err)
			}
			p.undoHeron("run-1")
			rows, err = g.As(TheOperator).FindRows(context.Background(), "heron", 5)
			if err != nil || len(rows) != 2 && !x.left || len(rows) != 3 && x.left {
				t.Errorf("%d notes: %+v %v", len(rows), rows, err)
			}
		})
	}
}

// Somebody comes into the directory whose note is open: once it is moved to
// their folder its copy is told to nobody, nor is it after the way back.
func TestTheCopyOfAnImportedPersonsNote(t *testing.T) {
	const from, text = "facts/context/quinn-rao.md", "Quinn Rao deploys from a window seat"
	t.Setenv("KARMAX_MEMORY_OUTBOX", "1")
	r, ctx := newOutRig(t), context.Background()
	r.st.files = map[string]string{from: text}
	f := NewFactory(t.TempDir(), r.db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns", PrimaryLocal: "acme"})
	f.UsePeopleDirs(PeopleDirsOn, StoreRegister{DB: r.db})
	s := NewScopes(f, r.db, "test", "acme", zap.NewNop())
	if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
		t.Fatal(err)
	}
	s.UsePeople(true)
	p := people{s, t, r.db}
	p.person("ada", "ada@example.com", "acme")
	g := p.Global()
	g.recordSource(from, text, Correction())
	flush := func() {
		t.Helper()
		if err := f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
	}
	move := func(from, to string) {
		t.Helper()
		for range 8 {
			got, err := g.Move(ctx, from, to, []string{text})
			if err != nil {
				t.Fatal(err)
			}
			if got.Step == MoveDone {
				return
			}
			flush()
		}
		t.Fatalf("%s never got to %s", from, to)
	}
	p.open("list")
	flush()
	if _, got := p.told("Quinn", ada); len(got.Results) != 1 {
		t.Fatalf("not open: %+v", got)
	}
	who, err := r.db.CreatePerson(store.Person{Name: "A Quinn Rao", Role: "colleague"}) // as an import does
	if err != nil {
		t.Fatal(err)
	}
	folder, _ := StoreRegister{DB: r.db}.Would(who.ID)
	to := PersonPath(folder.Slug, PartFacts)
	move(from, to)
	if s := p.state(from); s != store.CopyTaken { // before anybody reads
		t.Errorf("moved: the copy is %s", s)
	}
	if _, got := p.told("Quinn", ada); len(got.Results) != 0 {
		t.Errorf("told after the move: %+v", got.Results)
	}
	if got := p.propose(&wordJudge{}, 0, false); len(got.Lines) != 0 {
		t.Errorf("listed from the folder: %+v", got.Lines)
	}
	move(to, from)
	if _, got := p.told("Quinn", ada); len(got.Results) != 0 {
		t.Errorf("open by itself after the way back: %+v", got.Results)
	}
}

// A rule about somebody whose name begins with an initial, as a group's
// extraction writes it down: the operator's own goes to their rules.md with
// scopes on, which the group's next batch is not shown; else it is a fact in
// their folder, which only the group it was said in may take up again. Nobody
// opens either.
func TestARuleFromAGroupAboutSomebodyWithAnInitial(t *testing.T) {
	const text = "Quinn Rao must always be sent the agenda before a meeting."
	group := func(id string) Source {
		s := ChatSource("gchat", "ops@example.com", id, "", "", time.Now())
		s.Group, s.WriterOperator = true, true // as chatmemory's extract has it
		return s
	}
	for _, scopes := range []Scoping{ScopesOff, ScopesOn} {
		r, ctx := newPeopleRig(t, PeopleDirsOn), context.Background()
		r.f.UseScopes(scopes)
		r.person("quinn", "A Quinn Rao", nil, "whatsapp:"+quinnChat)
		e := about("Quinn Rao", text)
		e.Part, e.Source = KindRule, group("spaces/A")
		part := PartFacts
		if scopes == ScopesOn {
			part = PartRules
		}
		at := r.save(e)
		if want := PersonPath(r.slug("quinn"), part); at != want {
			t.Fatalf("scopes %v: filed at %s, want %s", scopes, at, want)
		}
		// shown is what the extraction of a group is shown (chatmemory's recall).
		shown := func(src Source) (n int) {
			t.Helper()
			who := src.Asker()
			who.Strict = true
			got, err := r.m.Recall(ctx, Query{Text: "Quinn Rao agenda", TopK: 5}, who)
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range got.Results {
				if as := src.AfterFact(h.Entry.Source); !as.Apart && !as.Unsure {
					n++
				}
			}
			return
		}
		want := 1
		if scopes == ScopesOn {
			want = 0
		}
		if n := shown(group("spaces/A")); n != want {
			t.Errorf("scopes %v: the group is shown %d, want %d", scopes, n, want)
		}
		if n := shown(group("spaces/B")); n != 0 {
			t.Errorf("scopes %v: another group is shown %d", scopes, n)
		}
		stored, err := r.m.As(TheOperator).Load(ctx, at)
		if err != nil || stored == nil {
			t.Fatal(stored, err)
		}
		if why, _, err := r.m.closedToAll(ctx, *stored, nil, true); err != nil || why != notPrivate {
			t.Errorf("scopes %v: closed for %q %v", scopes, why, err)
		}
	}
}
