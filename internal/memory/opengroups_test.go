package memory

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

const (
	aSpace   = "conv:gchat:op@example.com/spaces/AAA"
	aMessage = "conv:gchat:op@example.com/spaces/DDD" // a direct chat's id looks the same
)

func inSpace(space, id string) Source {
	return ChatSource("gchat", "op@example.com", "spaces/"+space, "U1", id, time.Now())
}

// asThread is a message in a thread of the space, as its event says it.
func asThread(space, id string) Source {
	s := inSpace(space, id)
	s.Chat = ""
	return s.in(bus.Conversation{Channel: "gchat", ID: "op@example.com/spaces/" + space + "/threads/" + strings.Repeat("T", 40), Wider: "op@example.com/spaces/" + space})
}

func (p people) proposeOf(o ProposeOptions) Proposal {
	p.t.Helper()
	got, err := p.ProposeOf(context.Background(), "acme", &wordJudge{}, o)
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

func lineTexts(lines []OpenLine) (out []string) {
	for _, l := range lines {
		out = append(out, l.Text)
	}
	slices.Sort(out)
	return out
}

func TestTheChatAConversationBelongsTo(t *testing.T) {
	now := asThread("AAA", "m")
	if now.WholeChat() != aSpace || inSpace("AAA", "m").WholeChat() != aSpace {
		t.Errorf("a thread belongs to %q", now.WholeChat())
	}
	cut := now.Conversation // an older record has this alone, without the space's id
	if strings.Contains(cut, "AAA") {
		t.Fatal("the key is not a cut one")
	}
	for in, want := range map[string]string{
		aSpace:                  aSpace,
		aSpace + "/threads/TTT": aSpace,
		cut:                     cut,
		"conv:gchat:o@e.co/spaces/AAA/thre-0123456789ab": "conv:gchat:o@e.co/spaces/AAA",
		"conv:slack:work/C1":                             "conv:slack:work/C1",
		"conv:slack:work/C1/1.2":                         "conv:slack:work/C1",
		"conv:whatsapp:1@g.us":                           "conv:whatsapp:1@g.us",
		"conv:github:o/r/pull/1":                         "conv:github:o/r/pull/1",
		"fleet:ada":                                      "fleet:ada",
		"":                                               "",
	} {
		if got := chatOf(in); got != want {
			t.Errorf("%q belongs to %q, want %q", in, got, want)
		}
	}
}

// A note from before the record said it: only who knows the space opens it.
func TestAnOldNoteOfASpaceIsListedByWhoKnowsTheSpace(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	g := p.Global()
	p.write(g, "Merlin deploys on Friday, SHARED.", inSpace("AAA", "m1"))
	p.write(g, "Heron deploys on Monday, SHARED.", asThread("AAA", "m2"))
	p.write(g, "Osprey deploys at night, BOB.", inSpace("DDD", "m3"))

	if got := p.proposeOf(ProposeOptions{}); len(got.Lines) != 0 {
		t.Fatalf("without the file: %+v", got.Lines)
	}
	o := ProposeOptions{Groups: []string{aSpace}}
	got := p.proposeOf(o)
	if want := []string{"Heron deploys on Monday, SHARED.", "Merlin deploys on Friday, SHARED."}; !slices.Equal(lineTexts(got.Lines), want) {
		t.Fatalf("with the file: %q", lineTexts(got.Lines))
	}
	for _, l := range got.Lines {
		if l.Group != groupSaid {
			t.Errorf("%s is a group's by %q", l.Text, l.Group)
		}
	}

	no, err := p.Open(ctx, "acme", "list", "op@example.com", got.Lines)
	if err != nil || no.Opened != 0 || len(no.Not) != 2 || !strings.Contains(no.Not[0], "--groups") {
		t.Fatalf("opened by who does not know the space: %+v %v", no, err)
	}
	if yes, err := p.OpenWith(ctx, "acme", "list", "op@example.com", got.Lines, OpenOptions{Groups: o.Groups}); err != nil || yes.Opened != 2 {
		t.Fatalf("%+v %v", yes, err)
	}
	// It stays open for as long as it is so, and the record says no more than before.
	if err := g.followAll(ctx); err != nil {
		t.Fatal(err)
	}
	if again := p.proposeOf(o); again.Open != 2 || len(again.Lines) != 0 {
		t.Errorf("%+v", again)
	}
	l := got.Lines[0]
	if err := g.db.AddMemorySources(rowsOf(g, l.ID, l.Text, inSpace("EEE", "m9"))); err != nil {
		t.Fatal(err)
	}
	if err := g.followAll(ctx); err != nil {
		t.Fatal(err)
	}
	if open, err := p.opened("acme"); err != nil || len(open) != 1 {
		t.Errorf("%d are open after one was also said in a direct chat, %v", len(open), err)
	}
}

// rowsOf records that a fact of a note was said there too.
func rowsOf(m *Manager, id, fact string, s Source) []store.MemorySourceRow {
	raw, _ := json.Marshal(s.Recorded())
	return []store.MemorySourceRow{{ID: "row-" + id + fact + s.Conversation, Namespace: m.namespace, Doc: docKey(m.namespace, id), Fact: factHash(fact),
		Audience: s.audience(), Source: string(raw), At: 1}}
}

// What a space says from now on is stored as a group's, which makes its older
// notes known too. A direct chat's never is.
func TestANewNoteSaysThatItsChatIsAGroup(t *testing.T) {
	p := somePeople(t)
	g := p.Global()
	p.write(g, "Osprey deploys at night, BOB.", inSpace("DDD", "m3"))
	p.write(g, "Merlin deploys on Friday, SHARED.", inSpace("AAA", "m1"))
	now := asThread("AAA", "m2")
	now.Group = true
	p.write(g, "Heron deploys on Monday, SHARED.", now)
	got := p.proposeOf(ProposeOptions{})
	by := map[string]string{}
	for _, l := range got.Lines {
		by[l.Group] = l.Text
	}
	if len(got.Lines) != 2 || !strings.HasPrefix(by[groupRecorded], "Heron") || !strings.HasPrefix(by[groupLater], "Merlin") {
		t.Fatalf("%+v", got.Lines)
	}

	alone := inSpace("DDD", "m4")
	alone.Direct = true
	p.write(g, "Osprey deploys on Sunday, BOB.", alone)
	for _, said := range [][]string{{aMessage}, {"spaces/AAA"}, {"conv:gchat:"}, {aSpace + " " + aMessage}} {
		if got, err := p.ProposeOf(context.Background(), "acme", &wordJudge{}, ProposeOptions{Groups: said}); err == nil {
			t.Errorf("%q was taken: %+v", said, got.Lines)
		}
	}
}

// One note with a fact of a group and one of a direct chat: the list has the
// group's fact alone, and so has the copy.
func TestAMixedNoteIsJudgedFactByFact(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	g := p.Global()
	const ours, theirs, whole = "Merlin deploys on Friday, SHARED.", "Merlin deploys late since BOB is ill.", "Heron deploys on Monday."
	known := inSpace("AAA", "m1")
	known.Group = true
	p.write(g, "## Of BOB\n"+ours+"\n\n## Later\n"+theirs, known)
	p.write(g, whole, known)
	all, err := g.As(TheOperator).Survey(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(e MemoryEntry) bool { return strings.Contains(e.Content, "Merlin") })
	if i < 0 {
		t.Fatalf("%+v", all)
	}
	id := all[i].ID
	if got := p.proposeOf(ProposeOptions{}); len(got.Lines) != 2 || got.Parted != 0 {
		t.Fatalf("before the direct chat: %+v", got)
	}
	if err := g.db.AddMemorySources(rowsOf(g, id, theirs, inSpace("DDD", "m2"))); err != nil {
		t.Fatal(err)
	}

	got := p.proposeOf(ProposeOptions{})
	if !slices.Equal(lineTexts(got.Lines), []string{whole, ours}) || got.Parted != 1 {
		t.Fatalf("%+v", got)
	}
	l := got.Lines[slices.IndexFunc(got.Lines, func(l OpenLine) bool { return l.Text == ours })]
	if l.ID != id || l.Fact == "" || l.Group != groupRecorded {
		t.Fatalf("%+v", l)
	}
	bad := l
	bad.Fact = factHash(theirs)
	bad.Text, bad.Sum = theirs, lineSum(theirs, l.From)
	if why := p.refused(false, bad); why == "" {
		t.Error("the direct chat's fact was opened")
	}
	asWhole := l
	asWhole.Fact = ""
	if why := p.refused(false, asWhole); why == "" {
		t.Error("the whole note was opened")
	}
	if o, err := p.Open(ctx, "acme", "list", "op@example.com", got.Lines); err != nil || o.Opened != 2 {
		t.Fatalf("%+v %v", o, err)
	}
	if err := g.followAll(ctx); err != nil {
		t.Fatal(err)
	}
	if told, _ := p.told("Merlin", ada); told != "SHARED" {
		t.Errorf("a colleague is told %q", told)
	}
	if again := p.proposeOf(ProposeOptions{}); again.Open != 2 || len(again.Lines) != 0 {
		t.Errorf("%+v", again)
	}
	if n, err := p.Close(ctx, "acme", "", []string{id}); err != nil || n != 1 {
		t.Errorf("%d closed, %v", n, err)
	}
}

// Only the service of a chat says that it is a group. A job hands it on.
func TestWhoSaysThatAChatIsAGroup(t *testing.T) {
	chat := func(kind bus.EventKind, more map[string]any) bus.Event {
		pay := map[string]any{"source": "gchat", "account": "op@example.com", "audience": "group",
			"conversation": map[string]any{"channel": "gchat", "id": "op@example.com/spaces/AAA"}}
		for k, v := range more {
			pay[k] = v
		}
		return bus.NewEvent(kind, "a", pay)
	}
	for name, c := range map[string]struct {
		evt  bus.Event
		want bool
	}{
		"a source's event":     {chat(bus.EventWebhookFired, nil), true},
		"a public channel":     {chat(bus.EventWebhookFired, map[string]any{"audience": "public"}), true},
		"a direct chat":        {chat(bus.EventWebhookFired, map[string]any{"audience": "dm"}), false},
		"not known":            {chat(bus.EventWebhookFired, map[string]any{"audience": "unknown"}), false},
		"a posted body":        {chat(bus.EventWebhookFired, map[string]any{"_webhook": "x"}), false},
		"a connector's":        {chat(bus.EventWebhookFired, map[string]any{"connector": "x"}), false},
		"a job that a group's": {chat(bus.EventScheduledJob, map[string]any{PayloadSource: `{"channel":"gchat","conversation":"` + aSpace + `","group":true}`}), true},
	} {
		if got := SourceOf(c.evt); got.Recorded().InGroup != c.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A space's reminder answers in the space, so the space's own notes are its own
// there; after a direct chat was read they are not.
func TestAGroupsReminderIsTheGroups(t *testing.T) {
	space := inSpace("AAA", "m1")
	space.Group = true
	for name, c := range map[string]struct {
		read func(context.Context)
		own  bool
	}{
		"nothing read":  {func(context.Context) {}, true},
		"a direct chat": {func(ctx context.Context) { SawChat(ctx, "gchat", "op@example.com", "spaces/DDD") }, false},
	} {
		ctx := InTurn(WithSource(context.Background(), space), new(Turn))
		c.read(ctx)
		later := SourceOf(bus.NewEvent(bus.EventScheduledJob, "a", CarrySource(ctx, map[string]any{"prompt": "x"})))
		if !later.several() || (later.origin() == originKnown) != c.own {
			t.Errorf("%s: %+v", name, later)
		}
		old := inSpace("AAA", "m0") // a record that does not say it
		if got := later.AfterFact(later.own(old)); (got.origin() == originKnown) != c.own {
			t.Errorf("%s: with its own note %+v", name, got)
		}
	}
	alone := inSpace("DDD", "m1")
	alone.Direct = true
	if later := SourceOf(bus.NewEvent(bus.EventScheduledJob, "a", CarrySource(WithSource(context.Background(), alone), nil))); later.several() {
		t.Errorf("a direct chat's: %+v", later)
	}
}
