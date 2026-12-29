package chatmemory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// realMemory is a syncer over a real memory manager.
func realMemory(t *testing.T) (*memory.ManagerFactory, *memory.Manager, *Syncer) {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	m := f.For("a", "a")
	return f, m, New(Config{Name: "wa", Service: "WhatsApp", Tag: "whatsapp", Location: time.UTC}, nil, m, nil, nil, nil, zap.NewNop())
}

func keep(t *testing.T, m *memory.Manager, text string, src memory.Source) {
	t.Helper()
	if err := m.Write(memory.MemoryEntry{Content: text, Tags: []string{"priya"}, Category: "context", Source: src}); err != nil {
		t.Fatal(err)
	}
}

const paid = "HR: Priya is paid 90k and joins on Friday."

// told is what a chat is told about Priya once the rule holds.
func told(t *testing.T, f *memory.ManagerFactory, m *memory.Manager, src memory.Source) string {
	t.Helper()
	f.UseScopes(memory.ScopesOn)
	got, err := m.Recall(context.Background(), memory.Query{Text: "Priya", TopK: 5}, src.Asker())
	if err != nil {
		t.Fatal(err)
	}
	out := ""
	for _, r := range got.Results {
		out += r.Entry.Content + "\n"
	}
	return out
}

// The operator's own chat is shown what is private. What the extractor makes of
// a private fact stays private.
func TestWhatIsMadeOfAPrivateFactStaysPrivate(t *testing.T) {
	src := memory.ChatSource("whatsapp", "", "c1", "", "", time.Now())
	for name, o := range map[string]op{
		"an update":      {Op: "update", Memory: 1, Fact: "Priya is paid 90k and joins on Monday.", Subject: "priya"},
		"said once more": {Op: "add", Fact: "Priya is paid 90k and joins on Monday.", Subject: "priya"},
	} {
		f, m, s := realMemory(t)
		s.operators["c1"] = true
		keep(t, m, paid, memory.Internal("me"))
		shown := s.recall(context.Background(), Chat{ID: "c1"}, []string{"Priya"}, src)
		if len(shown) != 1 {
			t.Fatalf("%s: shown %+v", name, shown)
		}
		var res Result
		s.apply(s.rightsOf(context.Background(), Chat{ID: "c1"}, src), []op{o}, shown, src, &res)
		if res.Added+res.Updated != 1 {
			t.Fatalf("%s: %+v", name, res)
		}
		if got := told(t, f, m, src); strings.Contains(got, "90k") {
			t.Errorf("%s: the chat is told %q", name, got)
		}
	}
}

func TestWhatAChatSaidIsStillTheChats(t *testing.T) {
	src := memory.ChatSource("whatsapp", "", "c1", "", "", time.Now())
	f, m, s := realMemory(t)
	keep(t, m, paid, memory.Internal("me"))
	keep(t, m, "Priya arrives by train.", src)
	shown := s.recall(context.Background(), Chat{ID: "c1"}, []string{"Priya"}, src)
	n := 0
	for i, r := range shown {
		if strings.Contains(r.Entry.Content, "train") {
			n = i + 1
		}
	}
	var res Result
	s.apply(s.rightsOf(context.Background(), Chat{ID: "c1"}, src), []op{
		{Op: "add", Fact: "Priya wants the desk by the window.", Subject: "priya"},
		{Op: "update", Memory: n, Fact: "Priya arrives by bus.", Subject: "priya"},
	}, shown, src, &res)
	got := told(t, f, m, src)
	if !strings.Contains(got, "window") || !strings.Contains(got, "bus") || strings.Contains(got, "90k") {
		t.Errorf("%+v; the chat is told %q", res, got)
	}
}

func TestTheExtractorSeesOnlyWhatTheChatMay(t *testing.T) {
	src := memory.ChatSource("whatsapp", "", "c1", "", "", time.Now())
	f, m, s := realMemory(t)
	f.UseScopes(memory.ScopesOn)
	keep(t, m, paid, memory.Internal("me"))
	keep(t, m, "Priya arrives by train.", src)
	shown := s.recall(context.Background(), Chat{ID: "c1"}, []string{"Priya"}, src)
	if len(shown) != 1 || !strings.Contains(shown[0].Entry.Content, "train") {
		t.Errorf("shown %+v", shown)
	}
}

// asUpdates finds that every fact brings the one about Friday up to date.
type asUpdates struct{}

func (asUpdates) Reconcile(_ context.Context, _ memory.MemoryEntry, held []memory.Candidate) (memory.Decision, error) {
	for _, c := range held {
		if strings.Contains(c.Text, "Friday") {
			return memory.Decision{Verdict: memory.VerdictUpdates, Of: c.ID, P: 1}, nil
		}
	}
	return memory.Decision{}, nil
}

// The write already took the fact's place, so forgetting the old handle after
// it must not take the new one.
func TestAnUpdateSurvivesAReconcilerThatMadeItInPlace(t *testing.T) {
	f, m, s := realMemory(t)
	f.UseReconciler(asUpdates{}, memory.ReconcileConfig{Merge: true})
	src := memory.ChatSource("whatsapp", "", "c1", "", "", time.Now())
	keep(t, m, "Priya joins on Friday.", src)
	shown := s.recall(context.Background(), Chat{ID: "c1"}, []string{"Priya"}, src)
	var res Result
	s.apply(s.rightsOf(context.Background(), Chat{ID: "c1"}, src), []op{{Op: "update", Memory: 1, Fact: "Priya joins on Monday.", Subject: "priya"}}, shown, src, &res)
	if got := told(t, f, m, src); got != "Priya joins on Monday.\n" {
		t.Errorf("%+v; memory holds %q", res, got)
	}
}

// The sync knows a chat by its service, a turn by the account it came through.
func TestALiveTurnIsToldWhatTheSyncFiled(t *testing.T) {
	f, m, _ := realMemory(t)
	keep(t, m, "Priya joins on Friday.", memory.ChatSource("whatsapp", "", "team@g.us", "", "", time.Now()))
	live := memory.SourceOf(bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
		"channel_type": "whatsapp", "karmax_channel_id": "main", "channel_id": "team@g.us"}})
	if got := told(t, f, m, live); !strings.Contains(got, "Friday") {
		t.Errorf("the chat is told %q", got)
	}
}

// A group's extraction could say a direct chat's note in other words, which
// nothing would tell from what the group said.
func TestAGroupsExtractionIsShownNoDirectNote(t *testing.T) {
	group := memory.ChatSource("whatsapp", "", "1@g.us", "", "", time.Now())
	group.Group = true
	direct := memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now())
	other := memory.ChatSource("whatsapp", "", "2@g.us", "", "", time.Now())
	forAll := other
	forAll.Audience = memory.AudienceBoundary
	forAll.Boundary, group.Boundary = "acme", "acme"
	for name, x := range map[string]struct {
		from  memory.Source
		group bool
		shown int
	}{
		"a direct chat's, to a group":   {direct, true, 1},
		"the app's, to a group":         {memory.Internal("app"), true, 1},
		"not recorded, to a group":      {memory.Source{Audience: memory.AudienceOperator}, true, 1},
		"the group's own":               {group, true, 2},
		"another group's, to a group":   {other, true, 1},
		"for all of its company":        {forAll, true, 2},
		"a direct chat's, to that chat": {direct, false, 1}, // and not the group's
	} {
		_, m, s := realMemory(t)
		keep(t, m, paid, x.from)
		keep(t, m, "Priya arrives by train.", group)
		src := group
		if !x.group {
			src = direct
		}
		shown := s.recall(context.Background(), Chat{ID: "c", IsGroup: x.group}, []string{"Priya"}, src)
		if len(shown) != x.shown {
			t.Errorf("%s: shown %+v", name, shown)
		}
	}
}

// Only WhatsApp's ids say that a chat is a group. Another's own notes are read
// back from the store without it, and still are its own.
func TestASpacesExtractionIsShownItsOwnNotes(t *testing.T) {
	for channel, id := range map[string]string{"gchat": "spaces/A", "mail": "thread-1"} {
		space := memory.ChatSource(channel, "ops@example.com", id, "", "", time.Now())
		space.Group = true
		other := memory.ChatSource(channel, "ops@example.com", "another", "", "", time.Now())
		other.Group = true
		direct := memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now())
		for name, x := range map[string]struct {
			from  memory.Source
			shown int
		}{"its own": {space, 1}, "another space's": {other, 0}, "a direct chat's": {direct, 0}, "not recorded": {memory.Source{Audience: memory.AudienceOperator}, 0}} {
			_, m, s := realMemory(t)
			keep(t, m, "Priya arrives by train.\n\n## Then\n\nPriya stays until Monday.", x.from)
			shown := s.recall(context.Background(), Chat{ID: id, IsGroup: true}, []string{"Priya"}, space)
			if len(shown) != x.shown {
				t.Errorf("%s, %s: shown %+v", channel, name, shown)
				continue
			}
			if x.shown == 1 {
				if as := s.narrowed(context.Background(), shown[0].Entry.ID, space); as.Apart || as.Unsure || as.Audience != space.Audience {
					t.Errorf("%s: what it corrects in it is not its own: %+v", channel, as)
				}
			}
		}
	}
}
