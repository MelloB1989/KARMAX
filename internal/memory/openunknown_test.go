package memory

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

func (p people) withUnknown(only ...string) Proposal {
	p.t.Helper()
	got, err := p.ProposeOf(context.Background(), "acme", &wordJudge{}, ProposeOptions{WithUnknown: true, Only: only})
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

// refused opens one line, which must not open, and gives back why.
func (p people) refused(read bool, l OpenLine) string {
	p.t.Helper()
	open := p.Open
	if read {
		open = p.OpenUnknownRead
	}
	o, err := open(context.Background(), "acme", "list", "op@example.com", []OpenLine{l})
	if o.Opened != 0 {
		p.t.Fatalf("read %v, %+v was opened", read, l)
	}
	if err != nil {
		return err.Error()
	}
	return o.Not[0]
}

var nobodyKnows = Source{Audience: AudienceOperator}

func TestANoteWithNoRecordedSourceIsOpenedOnlyByWhoReadIt(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	g := p.Global()
	p.write(g, "Merlin deploys on Friday.", nobodyKnows)
	p.write(g, "Heron deploys at night.", Internal("digest"))
	p.write(g, "Osprey deploys on Monday.", Correction())

	usual := p.propose(&wordJudge{}, 0, false)
	if usual.Unknown != 1 || usual.Scheduled != 1 || len(usual.Lines) != 1 || usual.Lines[0].From != CorrectionChannel || usual.Lines[0].Warning != "" {
		t.Fatalf("without being asked: %+v", usual)
	}
	got := p.withUnknown()
	if got.Unknown != 1 || got.Scheduled != 1 || len(got.Lines) != 2 || got.Recorded == 0 {
		t.Fatalf("asked: %+v", got)
	}
	unknown, scheduled, known := got.Lines[0], got.Lines[1], usual.Lines[0]
	if unknown.From != notRecorded {
		unknown, scheduled = scheduled, unknown
	}
	if unknown.From != "not recorded" || unknown.Warning != "may come from a direct chat" || !strings.Contains(unknown.Text, "Merlin") ||
		scheduled.From != "a scheduled run" || !strings.Contains(scheduled.Warning, "may repeat a direct chat") || !strings.Contains(scheduled.Text, "Heron") {
		t.Fatalf("%+v and %+v", unknown, scheduled)
	}
	if only := p.withUnknown(unknown.ID); len(only.Lines) != 1 || only.Lines[0] != unknown {
		t.Errorf("of one id: %+v", only)
	}

	for want, l := range map[string]OpenLine{"never recorded": unknown, "a scheduled run": scheduled} {
		if why := p.refused(false, l); !strings.Contains(why, want) || !strings.Contains(why, "--unknown-read") {
			t.Errorf("not said to be read: %s", why)
		}
	}
	with := func(l OpenLine, from, sum string) OpenLine { l.From, l.Sum = from, sum; return l }
	plain := textSum(unknown.Text)
	for name, l := range map[string]OpenLine{
		"another mark":              with(unknown, "slack", unknown.Sum),
		"another mark with its sum": with(unknown, "slack", plain),
		"the other mark":            with(unknown, fromSchedule, lineSum(unknown.Text, fromSchedule)),
		"an older version's list":   with(unknown, "not known", plain),
		"the mark without its sum":  with(unknown, notRecorded, plain),
		"a known one marked":        with(known, notRecorded, known.Sum),
		"a known one, with the sum": with(known, notRecorded, lineSum(known.Text, notRecorded)),
		"other words":               func() OpenLine { l := unknown; l.Text += " And more."; return l }(),
	} {
		for _, read := range []bool{false, true} {
			if why := p.refused(read, l); why == "" {
				t.Errorf("%s: no reason", name)
			}
		}
	}
	for _, open := range []func(context.Context, string, string, string, []OpenLine) (Opened, error){p.Open, p.OpenUnknownRead} {
		if o, err := open(ctx, "acme", "list", "op@example.com", []OpenLine{unknown, known}); err == nil || o.Opened != 0 {
			t.Errorf("a list of both kinds: %+v %v", o, err)
		}
	}
	if o, err := p.OpenUnknownRead(ctx, "acme", "list", "op@example.com", usual.Lines); err == nil || o.Opened != 0 {
		t.Errorf("a usual list, with the flag: %+v %v", o, err)
	}
	if o, err := p.OpenUnknownRead(ctx, "acme", "list", " ", got.Lines); err == nil || o.Opened != 0 {
		t.Errorf("read by nobody: %+v %v", o, err)
	}

	before, err := p.db.MemorySources([]string{docKey(g.namespace, unknown.ID)})
	if err != nil {
		t.Fatal(err)
	}
	o, err := p.OpenUnknownRead(ctx, "acme", "list", "op@example.com", got.Lines)
	if err != nil || o.Opened != 2 {
		t.Fatalf("%+v %v", o, err)
	}
	if after, err := p.db.MemorySources([]string{docKey(g.namespace, unknown.ID)}); err != nil || !slices.Equal(before, after) {
		t.Errorf("the original has another record: %+v, was %+v (%v)", after, before, err)
	}
	if u, err := p.Open(ctx, "acme", "usual", "op@example.com", usual.Lines); err != nil || u.Opened != 1 {
		t.Fatalf("%+v %v", u, err)
	}
	for l, basis := range map[OpenLine]string{unknown: store.CopyByReading, scheduled: store.CopyByReading, known: ""} {
		c, err := p.db.MemoryCopies(openTrail("acme", l.ID))
		if err != nil || len(c) != 1 || c[0].Basis != basis || c[0].By != "person:op@example.com" || c[0].At == 0 || basis != "" && c[0].List != o.List {
			t.Errorf("the record: %+v %v", c, err)
		}
	}
	if _, told := p.told("Merlin", ada); len(told.Results) != 1 {
		t.Errorf("ada is told %+v", told.Results)
	}
	if again := p.propose(&wordJudge{}, 0, false); again.Open != 3 || again.Unknown != 0 || again.Scheduled != 0 {
		t.Errorf("open already: %+v", again)
	}
	if n, err := p.CloseEvery(ctx, "other", true); n != 0 || err != nil {
		t.Errorf("another boundary's: %d %v", n, err)
	}
	if n, err := p.CloseEvery(ctx, "acme", true); n != 2 || err != nil || p.state(unknown.ID) != store.CopyTaken || p.state(known.ID) != store.CopyThere {
		t.Errorf("closed %d %v", n, err)
	}
	if _, err := p.OpenUnknownRead(ctx, "acme", "list", "op@example.com", got.Lines); err != nil {
		t.Fatal(err)
	}
	if n, err := p.Close(ctx, "acme", o.List, nil); n != 2 || err != nil {
		t.Errorf("by list: %d %v", n, err)
	}
	if still, err := p.StillOpen("acme"); err != nil || len(still) != 1 || !strings.HasPrefix(still[0], "usual@") {
		t.Errorf("open still: %v %v", still, err)
	}
	if n, err := p.CloseEvery(ctx, "acme", false); n != 1 || err != nil {
		t.Errorf("all of it: %d %v", n, err)
	}
}

// The flag lifts one reason, and no other.
func TestWhatIsPrivateStaysOutThoughUnknownIsAskedFor(t *testing.T) {
	direct := ChatSource("slack", "work", "D1", "U1", "m", time.Now())
	two := "Merlin deploys.\n\n## Then\n\nMerlin deploys twice."
	for name, e := range map[string]MemoryEntry{
		"a direct chat's":             {Content: "Merlin deploys.", Source: direct},
		"the app's":                   {Content: "Merlin deploys.", Source: Internal("app")},
		"about a person":              {Content: "Merlin deploys.", Category: "relationship", Source: nobodyKnows},
		"what may be a password":      {Content: "Merlin deploys with password: hunter2", Source: nobodyKnows},
		"a direct chat's and unknown": {Content: two, Source: direct},
	} {
		t.Run(name, func(t *testing.T) {
			p := somePeople(t)
			g, before := p.Global(), p.withUnknown()
			e.Role = "system"
			if e.Category == "" {
				e.Category = "context"
			}
			if err := g.Write(e); err != nil {
				t.Fatal(err)
			}
			all, err := g.As(TheOperator).Survey(context.Background(), 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range all {
				if !strings.Contains(x.Content, "Merlin") {
					continue
				}
				if e.Content == two { // one of its facts loses its record
					rows, err := p.db.MemorySources([]string{docKey(g.namespace, x.ID)})
					if err != nil || len(rows) != 2 {
						t.Fatal(rows, err)
					}
					if err := p.db.DropMemorySources([]string{rows[0].ID}); err != nil {
						t.Fatal(err)
					}
				}
				if why := p.refused(true, lineOf(x, notRecorded)); !strings.Contains(why, "it is private") {
					t.Error(why)
				}
			}
			if got := p.withUnknown(); got.Private != before.Private+1 || got.Unknown != before.Unknown || len(got.Lines) != 0 {
				t.Errorf("before %+v, now %+v", before, got)
			}
		})
	}
}

func TestACopyOpenedByReadingGoesWhenItsNoteIsKnownToBeADirectChats(t *testing.T) {
	p := somePeople(t)
	g := p.Global()
	p.write(g, "Merlin deploys on Friday.", nobodyKnows)
	l := p.withUnknown().Lines
	if o, err := p.OpenUnknownRead(context.Background(), "acme", "list", "op@example.com", l); err != nil || o.Opened != 1 {
		t.Fatalf("%+v %v", o, err)
	}
	p.recorded(g.namespace, l[0].ID, l[0].Text, ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
	if _, told := p.told("Merlin", ada); len(told.Results) != 0 || p.state(l[0].ID) != store.CopyTaken {
		t.Errorf("ada is told %+v, and the copy is %s", told.Results, p.state(l[0].ID))
	}
}

func TestATextSaysOnlyWhatWasOpened(t *testing.T) {
	const note = "Merlin deploys on Friday, from the main branch.\n\n## Then\n\nMerlin deploys twice."
	facts := factsIn(note)
	of := func(f []string) store.MemoryCopy { return store.MemoryCopy{Facts: strings.Join(f, " ")} }
	for text, want := range map[string]bool{
		note:                                         true,
		"Merlin deploys twice.":                      true,
		"Merlin deploys on Friday, from the…":        true,
		"Merlin deploys on Monday.":                  false,
		"Merlin deploys twice.\n\n## x\n\nBob pays.": false,
	} {
		if got := saysOnly(text, note, of(facts)); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	if saysOnly("Merlin deploys twice.", note, of(facts[:1])) {
		t.Error("a fact that was not opened is told")
	}
}
