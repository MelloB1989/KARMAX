package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

func (p people) propose(j ShareJudge, most int, dry bool) Proposal {
	p.t.Helper()
	got, err := p.Propose(context.Background(), "acme", j, most, dry)
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

// open opens all that is proposed, as one list.
func (p people) open(list string) []OpenLine {
	p.t.Helper()
	got := p.propose(&wordJudge{}, 0, false)
	if o, err := p.Open(context.Background(), "acme", list, "op@example.com", got.Lines); err != nil || o.Opened != len(got.Lines) || o.Opened == 0 {
		p.t.Fatalf("%+v %v", o, err)
	}
	return got.Lines
}

func (p people) state(origin string) string {
	p.t.Helper()
	c, err := p.db.MemoryCopies(openTrail("acme", origin))
	if err != nil || len(c) != 1 {
		p.t.Fatal(c, err)
	}
	return c[0].State
}

func TestACopyFollowsItsNote(t *testing.T) {
	ctx := WithSource(context.Background(), Correction())
	for name, x := range map[string]struct {
		change func(p people, id string) error
		again  bool // the new text is listed
	}{
		"forgotten": {func(p people, id string) error { return p.Global().Forget(WithEveryMemory(context.Background()), id) }, false},
		"corrected": {func(p people, id string) error {
			_, err := p.Global().Correct(WithEveryMemory(ctx), id, "Merlin deploys on Monday.")
			return err
		}, true},
		"rewritten": {func(p people, id string) error {
			return p.Global().Update(WithEveryMemory(ctx), id, "Merlin deploys on Monday.")
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := somePeople(t)
			p.write(p.Global(), "Merlin deploys on Friday.", Correction())
			l := p.open("list")[0]
			if _, r := p.told("Merlin", ada); len(r.Results) != 1 {
				t.Fatalf("not open: %+v", r)
			}
			if err := x.change(p, l.ID); err != nil {
				t.Fatal(err)
			}
			if s := p.state(l.ID); s != store.CopyTaken { // before anybody reads
				t.Errorf("the copy is %s", s)
			}
			if _, r := p.told("Merlin", ada); len(r.Results) != 0 {
				t.Errorf("told: %+v", r.Results)
			}
			got := p.propose(&wordJudge{}, 0, false)
			if listed := len(got.Lines) == 1 && strings.Contains(got.Lines[0].Text, "Monday"); listed != x.again || got.Open != 0 {
				t.Errorf("listed again: %+v", got)
			}
			if _, r := p.told("Merlin", ada); len(r.Results) != 0 {
				t.Errorf("opened by itself: %+v", r.Results)
			}
		})
	}
}

// A change that no code of memory saw is seen when the copy is read.
func TestACopyOfANoteThatChangedElsewhereIsNotTold(t *testing.T) {
	p := somePeople(t)
	p.write(p.Global(), "Merlin deploys on Friday.", Correction())
	l := p.open("list")[0]
	if err := p.db.UpdateMemoryEntry(l.ID, "Merlin deploys on Monday."); err != nil {
		t.Fatal(err)
	}
	if _, r := p.told("Merlin", ada); len(r.Results) != 0 || p.state(l.ID) != store.CopyTaken {
		t.Errorf("%+v, the copy is %s", r.Results, p.state(l.ID))
	}
}

func TestACopyOfAnOutdatedNote(t *testing.T) {
	p := somePeople(t)
	p.factory.UseFacts(FactsConfig{Mode: FactsMark})
	g := p.Global()
	p.write(g, "Merlin deploys on Friday.", Correction())
	l := p.open("list")[0]
	p.write(g, "Merlin deploys on Monday now.", Correction())
	doc := func(id, text string, at int64) store.MarkSide {
		return store.MarkSide{Doc: docKey(g.namespace, id), Path: id, Fact: factHash(text), Text: text, At: at}
	}
	all, err := g.As(TheOperator).Survey(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	newer := ""
	for _, e := range all {
		if strings.Contains(e.Content, "Monday") {
			newer = e.ID
		}
	}
	at := time.Now().Add(-time.Hour).UnixMilli()
	mark := store.MarkRow{ID: "m1", Namespace: g.namespace, Kind: store.MarkOutdated, At: at + 1,
		Old: doc(l.ID, "Merlin deploys on Friday.", at), New: doc(newer, "Merlin deploys on Monday now.", at+1)}
	g.deciding.Lock()
	err = g.saveNoted(&store.NoteChange{Namespace: g.namespace, Seen: -1, At: at + 1, Marks: []store.MarkRow{mark}})
	g.deciding.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if s := p.state(l.ID); s != store.CopyTaken {
		t.Errorf("the copy is %s", s)
	}
	got := p.propose(&wordJudge{}, 0, false)
	if got.Outdated != 1 || len(got.Lines) != 1 || !strings.Contains(got.Lines[0].Text, "Monday") {
		t.Errorf("%+v", got)
	}
	if o, err := p.Open(context.Background(), "acme", "list", "op@example.com", []OpenLine{l}); err != nil || o.Opened != 0 {
		t.Errorf("an outdated note was opened: %+v %v", o, err)
	}
}

// With GitLoom and the outbox before it, a document gets more facts, and loses one.
func TestACopyFollowsItsNoteInGitLoom(t *testing.T) {
	r, ctx := newOutRig(t), context.Background()
	f := NewFactory(t.TempDir(), r.db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns", PrimaryLocal: "acme"})
	s := NewScopes(f, r.db, "test", "acme", zap.NewNop())
	if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
		t.Fatal(err)
	}
	p, g := people{s, t, r.db}, s.Global()
	flush := func() {
		t.Helper()
		if err := f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
	}
	about := func(text string) {
		t.Helper()
		if err := g.Write(MemoryEntry{Role: "system", Content: text, Category: "context", Tags: []string{"merlin"}, Source: Correction()}); err != nil {
			t.Fatal(err)
		}
		flush()
	}
	about("Merlin deploys on Friday.")
	l := p.open("list")[0]
	flush()
	about("Merlin deploys from the main branch.")
	e, err := g.As(TheOperator).Load(ctx, l.ID)
	if err != nil || e == nil || CountFacts(e.Content) != 2 {
		t.Fatalf("the two are not one document: %+v %v", e, err)
	}
	if s := p.state(l.ID); s != store.CopyThere {
		t.Errorf("a fact beside it made the copy %s", s)
	}
	if got := p.propose(&wordJudge{}, 0, false); len(got.Lines) != 1 || got.Lines[0].ID != l.ID || !got.Lines[0].Older {
		t.Errorf("with a fact more: %+v", got)
	}
	if err := g.Forget(WithEveryMemory(context.Background()), l.ID); err != nil { // it only waits to be sent
		t.Fatal(err)
	}
	if s := p.state(l.ID); s != store.CopyTaken {
		t.Errorf("the copy is %s", s)
	}
	flush()
	r.st.set(func() {
		for path, text := range r.st.files {
			if strings.Contains(text, "Merlin deploys on Friday") {
				t.Errorf("%s has it still", path)
			}
		}
	})
}

func TestANoteOfWhichAPartHasNoSourceIsCounted(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	g := p.Global()
	p.write(g, "Merlin deploys on Friday.\n\n## Then\n\nMerlin deploys twice.", Correction())
	p.write(g, "Merlin deploys, and nobody knows who said so.", Source{Audience: AudienceOperator})
	l := p.propose(&wordJudge{}, 0, false).Lines
	if len(l) != 1 {
		t.Fatalf("%+v", l)
	}
	rows, err := p.db.MemorySources([]string{docKey(g.namespace, l[0].ID)})
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	if err := p.db.DropMemorySources([]string{rows[0].ID}); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		if got := p.propose(&wordJudge{}, 0, dry); got.Unknown != 2 || got.Parted != 1 || !dry && (len(got.Lines) != 1 || got.Lines[0].Fact == "") {
			t.Errorf("dry %v: %+v", dry, got)
		}
	}
	if o, err := p.Open(ctx, "acme", "list", "op@example.com", l); err != nil || o.Opened != 0 || !strings.Contains(o.Not[0], "never recorded") {
		t.Errorf("opened: %+v %v", o, err)
	}
}

// What was said in a direct chat stays closed when it is corrected from
// somewhere else, and a correction from nowhere known is not listed.
func TestACorrectionDoesNotHideADirectChat(t *testing.T) {
	for name, x := range map[string]struct {
		from Source
		by   context.Context
		want Proposal
	}{
		"direct chat": {ChatSource("slack", "work", "D1", "U1", "m", time.Now()), WithSource(context.Background(), Internal("app")), Proposal{Private: 1}},
		"unknown":     {Correction(), context.Background(), Proposal{Unknown: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			p := somePeople(t)
			g, before := p.Global(), p.propose(&wordJudge{}, 0, true)
			saved, err := g.Save(context.Background(), putNote("Merlin deploys on Friday.", x.from))
			if err != nil {
				t.Fatal(err)
			}
			id := saved.Of
			all, err := g.As(TheOperator).Survey(context.Background(), 100)
			for _, e := range all {
				if strings.Contains(e.Content, "Merlin") {
					id = e.ID
				}
			}
			if err != nil || id == "" {
				t.Fatal(id, err)
			}
			for range 2 { // corrected twice, it is made from three
				if _, err := g.Correct(WithEveryMemory(x.by), id, "Merlin deploys on Monday."); err != nil {
					t.Fatal(err)
				}
			}
			got := p.propose(&wordJudge{}, 0, true)
			if got.Private-before.Private != x.want.Private || got.Unknown-before.Unknown != x.want.Unknown {
				t.Errorf("before %+v, now %+v", before, got)
			}
		})
	}
}

func TestANoteIsJudgedOnce(t *testing.T) {
	p, j := somePeople(t), &wordJudge{}
	for i := range 45 {
		p.write(p.Global(), fmt.Sprintf("Merlin deploys number %d.", i), Correction())
	}
	for i, want := range []int{20, 40, 46, 46} { // with the one of somePeople
		if i == 1 {
			if got := p.propose(j, 1, true); got.Calls != 1 || got.Known != 20 || j.calls != 1 {
				t.Errorf("a dry run: %+v after %d calls", got, j.calls)
			}
		}
		if got := p.propose(j, 1, false); len(got.Lines)+got.Unsure != want || got.Left != 46-want {
			t.Errorf("run %d: %d of the organisation, %d unsure, %d left; want %d", i, len(got.Lines), got.Unsure, got.Left, want)
		}
	}
	if j.calls != 3 {
		t.Errorf("%d calls, want 3", j.calls)
	}
}

func TestAListIsKnownByWhatIsInIt(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	p.write(p.Global(), "Merlin deploys on Friday.", Correction())
	first := p.open("list.json")
	p.write(p.Global(), "Merlin deploys twice.", Correction())
	second := p.open("list.json")
	if _, err := p.Close(ctx, "acme", "list.json", nil); err == nil || !strings.Contains(err.Error(), ListID("list.json", first)) {
		t.Errorf("two lists of one name: %v", err)
	}
	if n, err := p.Close(ctx, "acme", ListID("renamed.json", first), nil); n != 1 || err != nil || p.state(second[0].ID) != store.CopyThere {
		t.Errorf("the first: %d %v", n, err)
	}
	if n, err := p.Close(ctx, "acme", "list.json", nil); n != 1 || err != nil {
		t.Errorf("the only one left: %d %v", n, err)
	}
}

func TestWithoutPeopleASessionIsToldWhatIsShared(t *testing.T) {
	p := somePeople(t)
	p.UsePeople(false)
	all := ada
	all.Reach = ReachAll
	for _, who := range []PersonAsker{ada, all} {
		if got, r := p.told("Kestrel", who); got != "SHARED" || r.Own {
			t.Errorf("%s: %q, own %v", who.Reach, got, r.Own)
		}
	}
	if err := p.KeepFor(context.Background(), ada, "Osprey.", "x"); !errors.Is(err, ErrNotKept) {
		t.Errorf("kept: %v", err)
	}
}
