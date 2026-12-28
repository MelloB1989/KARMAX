package memory

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

// A note of a direct chat whose source was never recorded (it is older than the records, or its row is lost) is
// private, or at least the list says that nobody knows where it is from.
func TestReviewOpenANoteOfUnknownSource(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	g := p.Global()
	p.write(g, "Merlin deploys, BOB said in a direct chat.", ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
	all, err := g.As(TheOperator).Survey(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if strings.Contains(e.Content, "Merlin") {
			rows, err := p.db.MemorySources([]string{docKey(g.namespace, e.ID)})
			if err != nil || len(rows) == 0 {
				t.Fatal(rows, err)
			}
			for _, r := range rows {
				if err := p.db.DropMemorySources([]string{r.ID}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	got, err := p.Propose(ctx, "acme", &wordJudge{}, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range got.Lines {
		t.Errorf("listed, from %q: %s", l.From, l.Text)
	}
}

// Close, while the copy is still on its way to GitLoom, takes it back too.
func TestReviewOpenTakenBackBeforeItArrived(t *testing.T) {
	r := newOutRig(t)
	f := NewFactory(t.TempDir(), r.db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns"})
	s, ctx := NewScopes(f, r.db, "test", "acme", zap.NewNop()), context.Background()
	if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, putNote("Heron one is here.", Internal("x")), For{Shared: "acme"}, Trail{ID: "t1"}); err != nil {
		t.Fatal(err)
	}
	n, err := s.TakeBack(ctx, "t1")
	t.Logf("taken back: %d %v", n, err)
	if err := f.FlushOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	r.st.set(func() {
		for path, text := range r.st.files {
			if strings.Contains(text, "Heron one") {
				t.Errorf("it is there after it was taken back (%d, %v): %s", n, err, path)
			}
		}
	})
}

// The route makes a Scopes for every request, so two openings at once share no lock.
func TestReviewOpenTwiceAtOnce(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	for i := range 20 {
		p.write(p.Global(), fmt.Sprintf("Merlin deploys number %d.", i), Internal(CorrectionChannel))
	}
	got, err := p.Propose(ctx, "acme", &wordJudge{}, 0, false)
	if err != nil || len(got.Lines) == 0 {
		t.Fatal(got, err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := NewScopes(p.factory, p.db, p.agentID, p.global, zap.NewNop())
			if err := s.UseShared(map[string]string{"acme": "acme-shared", "other": "other-shared"}); err != nil {
				t.Error(err)
			}
			if _, err := s.Open(ctx, "acme", "list-1", "op@example.com", got.Lines); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, err := p.Close(ctx, "acme", "list-1", nil); err != nil {
		t.Fatal(err)
	}
	left, err := p.factory.For("x", "acme-shared").As(TheOperator).Survey(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range left {
		if strings.Contains(e.Content, "Merlin") {
			n++
		}
	}
	if n > 0 {
		t.Errorf("%d copies are left after the list was closed", n)
	}
}

// With a limit of calls, a second run goes on where the first stopped.
func TestReviewOpenProposeGoesOn(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	for i := range 45 {
		p.write(p.Global(), fmt.Sprintf("Merlin pay number %d.", i), Internal(CorrectionChannel))
	}
	first, err := p.Propose(ctx, "acme", &wordJudge{}, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.Propose(ctx, "acme", &wordJudge{}, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Left == 0 || second.Left >= first.Left {
		t.Errorf("left after the first run %d, after the second %d", first.Left, second.Left)
	}
}

// The same with GitLoom as the store and the outbox before it.
func TestReviewOpenTwiceAtOnceWithGitLoom(t *testing.T) {
	r := newOutRig(t)
	f := NewFactory(t.TempDir(), r.db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: r.url, Namespace: "test-ns"})
	ctx := context.Background()
	scopes := func() *Scopes {
		s := NewScopes(f, r.db, "test", "acme", zap.NewNop())
		if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
			t.Error(err)
		}
		return s
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := scopes()
			for i := range 10 {
				trail := fmt.Sprintf("open:acme:n%d", i)
				_, _ = s.TakeBack(ctx, trail) // one that another took meanwhile is an error, and no harm
				if _, err := s.Put(ctx, putNote(fmt.Sprintf("Heron %d is here.", i), Internal("x")), For{Shared: "acme"}, Trail{ID: trail, List: "l"}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	count := func() (n int) {
		if err := f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
		r.st.set(func() {
			for _, text := range r.st.files {
				n += strings.Count(text, "Heron")
			}
		})
		return
	}
	t.Logf("there before the close: %d", count())
	if n, err := scopes().Close(ctx, "acme", "l", nil); err != nil {
		t.Fatal(n, err)
	}
	if n := count(); n > 0 {
		t.Errorf("%d are left after the list was closed", n)
	}
}

// Who takes a sentence out of a note's text in the list does not have that sentence opened.
func TestReviewOpenATextThatWasCut(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	p.write(p.Global(), "Merlin deploys on Friday. BOB earns too little.", Internal(CorrectionChannel))
	got, err := p.Propose(ctx, "acme", &wordJudge{}, 0, false)
	if err != nil || len(got.Lines) != 1 {
		t.Fatal(got, err)
	}
	got.Lines[0].Text = "Merlin deploys on Friday."
	o, err := p.Open(ctx, "acme", "list-1", "op@example.com", got.Lines)
	if err != nil {
		t.Fatal(err)
	}
	if _, r := p.told("Merlin", ada); len(r.Results) > 0 && strings.Contains(r.Results[0].Entry.Content, "BOB") {
		t.Errorf("opened %+v, and ada is told what was cut: %s", o, r.Results[0].Entry.Content)
	}
}
