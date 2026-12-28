package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// The review of memory for one person: what fails here is a finding, what passes is a try that did not break it.

// Logins that look like ada's, or have hers in them, are nobody.
func TestReviewNamesThatLookAlike(t *testing.T) {
	p := somePeople(t)
	p.person("mark", "mark@example.com", "acme")
	p.write(p.ForMember("mark"), "Kestrel word of ZOE.", fleetSaid("mark")) // a word that sees knows
	for _, login := range []string{"\u0430da@example.com", "ada@example.com.example.net", "ada@example.co", "ada", "ada@examp1e.com", "a.da@example.com", "ada+x@example.com",
		"ada@example.com,bob@example.com", "%", "ada@example.com\x00", "ada\u200b@example.com", "mar\u212a@example.com"} {
		for _, reach := range []Reach{ReachOwn, ReachOrganisation} {
			if got, r := p.told("Kestrel", PersonAsker{Login: login, Email: "ada@example.com", Reach: reach}); got != "" || r.Own {
				t.Errorf("%q (%s) is told %q", login, reach, got)
			}
		}
		if err := p.KeepFor(context.Background(), PersonAsker{Login: login}, "Osprey.", "x"); !errors.Is(err, ErrNotKept) {
			t.Errorf("%q keeps: %v", login, err)
		}
	}
}

// A login that goes to another person, a company that is left, and a person that is unmapped hold for the next question.
func TestReviewWhatChangesHoldsAtOnce(t *testing.T) {
	p := somePeople(t)
	if got, _ := p.told("Kestrel", ada); got != "SHARED ADA" {
		t.Fatal(got)
	}
	if err := p.db.MapMember(store.Member{ExternalKind: "tailnet", ExternalID: "ada@example.com", Member: "zoe"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.told("Kestrel", ada); got != "ELSEWHERE ZOE" {
		t.Errorf("her login is zoe's now: %q", got)
	}
	if err := p.db.UnmapMember("tailnet", "ada@example.com"); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.told("Kestrel", ada); got != "" {
		t.Errorf("unmapped: %q", got)
	}
}

// What one keeps from a session stays one's own: it is not proposed to all, and Put refuses it without a person.
func TestReviewWhatWasSaidAloneIsNotShared(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	if err := p.KeepFor(ctx, ada, "Osprey deploys, says ADA.", "team-1"); err != nil {
		t.Fatal(err)
	}
	got, err := p.Propose(ctx, "acme", &wordJudge{}, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range got.Lines {
		if strings.Contains(l.Text, "ADA") {
			t.Errorf("proposed: %+v", l)
		}
	}
	for name, s := range map[string]Source{
		"a direct chat": ChatSource("slack", "work", "D1", "U1", "m", time.Now()), "the fleet": fleetSaid("ada"),
		"whatsapp": ChatSource("whatsapp", "main", "919999999999@s.whatsapp.net", "U1", "m", time.Now()),
	} {
		for _, by := range []string{"rules", "", "person:", "person: "} {
			if _, err := p.Put(ctx, putNote("Osprey SHARED.", s), For{Shared: "acme"}, Trail{ID: "r-" + name, By: by}); !errors.Is(err, ErrDirect) {
				t.Errorf("%s by %q: %v", name, by, err)
			}
		}
	}
}

// Whoever reads the list sees 160 characters of a note. What is after them is opened unread, and nothing says so.
func TestReviewTheListShowsWhatIsOpened(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	p.write(p.Global(), "Merlin deploys on Friday. "+strings.Repeat("The build runs first, then the checks. ", 6)+"BOB is to be let go in March.", Internal(CorrectionChannel))
	got, err := p.Propose(ctx, "acme", &wordJudge{}, 0, false)
	if err != nil || len(got.Lines) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	l := got.Lines[0]
	if _, err := p.Open(ctx, "acme", "list-1", "op@example.com", got.Lines); err != nil {
		t.Fatal(err)
	}
	if told, _ := p.told("Merlin", ada); strings.Contains(told, "BOB") && !strings.Contains(l.Text, "BOB") && !strings.Contains(l.Text, "…") {
		t.Errorf("ada is told of BOB, and the list had only: %s", l.Text)
	}
}

// Read, put and taken back at once: nobody is told another's, and what was taken back is gone.
func TestReviewAtOnce(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			id := fmt.Sprintf("r%d", i)
			for range 5 {
				if _, err := p.Put(ctx, putNote("Heron SHARED "+id, Internal("test")), For{Shared: "acme"}, Trail{ID: id, By: "rules"}); err != nil {
					t.Error(err)
				}
				if _, err := p.TakeBack(ctx, id); err != nil {
					t.Error(err)
				}
			}
		})
		wg.Go(func() {
			for range 10 {
				got, err := p.RecallFor(ctx, Query{Text: "Kestrel Heron", TopK: 20}, zoe)
				if err != nil {
					t.Error(err)
				}
				for _, r := range got.Results {
					if !strings.Contains(r.Entry.Content, "ELSEWHERE") && !strings.Contains(r.Entry.Content, "ZOE") {
						t.Errorf("zoe is told %q", r.Entry.Content)
					}
				}
			}
		})
	}
	wg.Wait()
	if _, got := p.told("Heron", ada); len(got.Results) != 0 {
		t.Errorf("after all was taken back: %d", len(got.Results))
	}
}
