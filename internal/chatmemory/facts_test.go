package chatmemory

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// learner is a memory that takes facts, and can fail at one.
type learner struct {
	*fakeMemory
	said []memory.Said
	gone []memory.Source
	fail int // the nth message fails, once
}

func (l *learner) Learn(_ context.Context, said ...memory.Said) error {
	for _, s := range said {
		if l.fail > 0 {
			if l.fail--; l.fail == 0 {
				return errors.New("disk full")
			}
		}
		l.said = append(l.said, s)
	}
	return nil
}

func (l *learner) Unsay(_ context.Context, s memory.Source) error {
	l.gone = append(l.gone, s)
	return nil
}

func reads(cs ...claim) string {
	b, _ := json.Marshal(map[string]any{"facts": cs})
	return "Here it is:\n```json\n" + string(b) + "\n```"
}

const (
	omar  = "111:4@s.whatsapp.net"
	group = "g1@g.us"
)

func factsHarness(t *testing.T, cfg Config) (*harness, *learner) {
	t.Helper()
	cfg.Facts = true
	if cfg.OperatorIDs == nil {
		cfg.OperatorIDs = []string{"999@s.whatsapp.net"}
	}
	h := newHarness(t, cfg)
	l := &learner{fakeMemory: h.mem}
	h.s.mem = l
	h.src.names[omar], h.src.names["111"] = "Omar Haddad", "Omar Haddad"
	return h, l
}

func (h *harness) tick(t *testing.T) Result {
	t.Helper()
	res, err := h.s.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestTheReaderSaysWhoClaimedWhatAndWhen(t *testing.T) {
	kolkata := time.FixedZone("IST", 19800)
	h, l := factsHarness(t, Config{Location: kolkata, Boundary: func(c Chat) string { return "co:" + c.Name }})
	h.chat(group, "Kestrel", true,
		msg("m1", group, omar, "hey", t0, false),
		msg("m2", group, omar, "staging moved to birch, and I'm away till the 14th", t0.Add(time.Minute), false),
		msg("m3", group, "", "noted", t0.Add(2*time.Minute), true),
		msg("m4", group, "", "office opens at 9 now", t0.Add(3*time.Minute), true))
	h.ask.replies = []string{reads(
		claim{Line: 2, Fact: "The staging host of Kestrel is birch.", About: "Kestrel", Matter: "staging host", Value: "birch", Kind: "Changed", Asked: []string{"a", "b", "c", "d"}},
		claim{Line: 2, Fact: "Omar Haddad is away until 2026-11-14.", About: "Omar Haddad <111>", Matter: "leave", Value: "away", Kind: "stated", Until: "2026-11-14"},
		claim{Line: 4, Fact: "Quinn's office opens at 9.", About: "Quinn <999>", Matter: "opening hours", Value: "9", Kind: "nonsense"},
		claim{Line: 9, Fact: "x", About: "x", Matter: "x", Value: "x"},
	)}
	res := h.tick(t)
	if res.Added != 3 || res.Refused != 1 || len(l.said) != 2 || len(l.writes) != 0 {
		t.Fatalf("result %+v, said %+v, writes %v", res, l.said, l.writes)
	}
	a, b := l.said[0], l.said[1]
	if a.Source.MessageID != "m2" || a.Source.Person != omar || !a.Source.At.Equal(t0.Add(time.Minute)) || a.Source.Chat != group || a.Source.Channel != "whatsapp" || a.Source.Boundary != "co:Kestrel" {
		t.Errorf("source %+v", a.Source)
	}
	if a.Name != "Omar Haddad" || a.Place != "Kestrel" || a.Room != nil || a.Claims[0].Kind != memory.KindChanged || a.Claims[0].Value != "birch" || len(a.Claims[0].Asked) != 3 || a.Claims[0].Handle != "" {
		t.Errorf("said %+v", a)
	}
	if c := a.Claims[1]; c.About != "Omar Haddad" || c.Handle != omar || !c.Until.Equal(time.Date(2026, 11, 14, 23, 59, 59, 0, kolkata)) {
		t.Errorf("the speaker's own %+v", c)
	}
	if c := b.Claims[0]; b.Source.Person != "999@s.whatsapp.net" || b.Name != "Quinn" || c.Handle != "999@s.whatsapp.net" || c.Kind != memory.KindStated {
		t.Errorf("the operator's %+v", b)
	}
	p := h.ask.prompts[0]
	for _, want := range []string{"2 [2026-10-30 02:31] Omar Haddad <111>: staging", "4 [2026-10-30 02:33] Quinn <999>: office", "WhatsApp group called Kestrel"} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, p)
		}
	}
}

func TestKarmaxAndSecretsGiveNoFacts(t *testing.T) {
	h, l := factsHarness(t, Config{})
	h.chat("111@s.whatsapp.net", "", false,
		msg("m1", "", "", "Kestrel is on alder", t0, true),
		msg("m2", "", omar, "the wifi password is hunter22x", t0.Add(time.Minute), false))
	h.sent["111@s.whatsapp.net|Kestrel is on alder"] = true
	h.ask.replies = []string{reads(
		claim{Line: 1, Fact: "Kestrel's host is alder.", About: "Kestrel", Matter: "host", Value: "alder", Kind: "stated"},
		claim{Line: 2, Fact: "The wifi password is hunter22x.", About: "office", Matter: "wifi", Value: "hunter22x", Kind: "stated"},
		claim{Line: 2, Fact: "The office has a wifi.", About: "office", Matter: "password", Value: "hunter22x", Kind: "stated"})}
	if res := h.tick(t); len(l.said) != 0 || res.Refused != 3 {
		t.Fatalf("%+v, said %+v", res, l.said)
	}
}

func TestADirectChatHasTwoReaders(t *testing.T) {
	h, l := factsHarness(t, Config{})
	fact := claim{Line: 1, Fact: "Kestrel's host is alder.", About: "Kestrel", Matter: "host", Value: "alder", Kind: "stated"}
	h.chat("111@s.whatsapp.net", "", false, msg("m1", "", omar, "Kestrel is on alder", t0, false))
	h.chat("222@s.whatsapp.net", "", false, msg("m1", "", "", "Kestrel is on alder", t0, true))
	h.ask.replies = []string{reads(fact), reads(fact)}
	h.tick(t)
	for _, s := range l.said {
		if s.Source.Person == omar {
			if s.Room == nil || !slices.Equal(s.Room.Members, []string{"999@s.whatsapp.net", omar}) || s.Place != "a direct chat" {
				t.Errorf("room %+v, place %q", s.Room, s.Place)
			}
		} else if s.Room != nil {
			t.Errorf("only the operator wrote, and the readers are %+v", s.Room)
		}
	}
	if len(l.said) != 2 {
		t.Fatalf("said %+v", l.said)
	}
}

type rosterSource struct {
	*fakeSource
	room *memory.Room
}

func (r rosterSource) Readers(context.Context, Chat) (memory.Room, bool) {
	if r.room == nil {
		return memory.Room{}, false
	}
	return *r.room, true
}

func TestTheSourceSaysWhoReadsAGroup(t *testing.T) {
	for _, room := range []*memory.Room{nil, {Members: []string{"1", "2"}, OpenTo: "north"}} {
		h, l := factsHarness(t, Config{})
		h.s.src = rosterSource{h.src, room}
		h.chat(group, "Kestrel", true, msg("m1", group, omar, "Kestrel is on alder", t0, false))
		h.ask.replies = []string{reads(claim{Line: 1, Fact: "Kestrel's host is alder.", About: "Kestrel", Matter: "host", Value: "alder"})}
		h.tick(t)
		if len(l.said) != 1 || (l.said[0].Room == nil) != (room == nil) || room != nil && l.said[0].Room.OpenTo != "north" {
			t.Errorf("room %+v: said %+v", room, l.said)
		}
	}
}

// What cannot be learned is read again: the chat's cursor stays.
func TestAFactThatIsNotKeptIsReadAgain(t *testing.T) {
	h, l := factsHarness(t, Config{})
	h.chat(group, "Kestrel", true, msg("m1", group, omar, "Kestrel is on alder", t0, false), msg("m2", group, omar, "Osprey is on birch", t0.Add(time.Second), false))
	reply := reads(claim{Line: 1, Fact: "Kestrel's host is alder.", About: "Kestrel", Matter: "host", Value: "alder"},
		claim{Line: 2, Fact: "Osprey's host is birch.", About: "Osprey", Matter: "host", Value: "birch"})
	h.ask.replies = []string{reply, reply}
	l.fail = 2
	if _, err := h.s.Tick(context.Background()); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Tick: %v", err)
	}
	if len(h.saves) != 0 {
		t.Fatalf("the cursor moved past a fact that was not kept: %+v", h.saves)
	}
	h.tick(t)
	if len(h.saves) != 1 || len(l.said) != 3 || l.said[2].Source.MessageID != "m2" {
		t.Errorf("saves %+v, said %+v", h.saves, l.said)
	}

	h.s.mem = h.mem // a memory without the rules
	h.src.chats[0].LastMessageAt = t0.Add(time.Hour)
	h.src.msgs["|"+group] = append(h.src.msgs["|"+group], msg("m3", group, omar, "and wren on cedar", t0.Add(time.Hour), false))
	if _, err := h.s.Tick(context.Background()); !errors.Is(err, errNotKept) {
		t.Errorf("Tick: %v", err)
	}
}

func TestAnUnreadableAnswerToAnEditKeepsWhatIsKnown(t *testing.T) {
	h, l := factsHarness(t, Config{})
	chat := Chat{ID: group, IsGroup: true}
	h.ask.replies = []string{"sorry, no"}
	if err := h.s.Again(context.Background(), chat, msg("m1", group, omar, "Kestrel is on cedar", t0, false)); err == nil {
		t.Error("an edit nobody could read was taken for one that says nothing")
	}
	if len(l.said) != 0 {
		t.Errorf("said %+v", l.said)
	}
	h.ask.replies = []string{reads()}
	if err := h.s.Again(context.Background(), chat, msg("m1", group, omar, "never mind", t0, false)); err != nil {
		t.Fatal(err)
	}
	if len(l.said) != 1 || len(l.said[0].Claims) != 0 || l.said[0].Source.MessageID != "m1" {
		t.Errorf("said %+v", l.said)
	}
}

// The whole way, with the real memory: read, edited, deleted, and a message
// deleted before it was read.
func TestEditsAndDeletionsReachMemory(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	defer f.StopAll()
	f.UseFacts(memory.FactsConfig{Mode: memory.FactsHere})
	m := f.For("a", "ns")
	h, _ := factsHarness(t, Config{})
	h.s.mem = m
	ctx := context.Background()
	recall := func() string {
		t.Helper()
		got, err := m.Recall(ctx, memory.Query{Text: "what is the staging host of Kestrel?", TopK: 5}, memory.TheOperator)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range got.Results {
			out = append(out, r.Entry.Content)
		}
		return strings.Join(out, "\n")
	}
	says := func(value, kind string) string {
		return reads(claim{Line: 1, Fact: "The staging host of Kestrel is " + value + ".", About: "Kestrel", Matter: "staging host", Value: value, Kind: kind})
	}
	chat := Chat{ID: group, Name: "Kestrel", IsGroup: true}
	first, second := msg("m1", group, omar, "staging is alder", t0, false), msg("m2", group, omar, "staging moved to birch", t0.Add(time.Hour), false)
	h.add(chat, first)
	h.ask.replies = []string{says("alder", "stated")}
	h.tick(t)

	h.src.chats[0].LastMessageAt = second.At
	h.src.msgs["|"+group] = []Message{first, second}
	h.ask.replies = []string{says("birch", "changed")}
	h.tick(t)
	if got := recall(); !strings.HasPrefix(got, "The staging host of Kestrel is birch") || !strings.Contains(got, "Earlier, no longer so: alder") {
		t.Errorf("read: %q", got)
	}
	second.Content = "staging moved to cedar"
	h.ask.replies = []string{says("cedar", "changed")}
	if err := h.s.Again(ctx, chat, second); err != nil {
		t.Fatal(err)
	}
	if got := recall(); !strings.HasPrefix(got, "The staging host of Kestrel is cedar") || strings.Contains(got, "birch") {
		t.Errorf("edited: %q", got)
	}
	if err := h.s.Gone(ctx, chat, "m2"); err != nil {
		t.Fatal(err)
	}
	if got := recall(); !strings.HasPrefix(got, "The staging host of Kestrel is alder") || strings.Contains(got, "cedar") || strings.Contains(got, "Earlier") {
		t.Errorf("deleted: %q", got)
	}
	third := msg("m3", group, omar, "staging is dogwood", t0.Add(2*time.Hour), false)
	if err := h.s.Gone(ctx, chat, "m3"); err != nil {
		t.Fatal(err)
	}
	h.src.chats[0].LastMessageAt = third.At
	h.src.msgs["|"+group] = []Message{first, third}
	h.ask.replies = []string{says("dogwood", "changed")}
	h.tick(t)
	if got := recall(); strings.Contains(got, "dogwood") {
		t.Errorf("deleted before it was read: %q", got)
	}
}

func TestANoteIsTakenApart(t *testing.T) {
	ask := &recorder{}
	read := NoteReader(ask.ask, time.UTC)
	note := memory.MemoryEntry{Content: "Omar leads delivery at Fabrikam and is away until 2026-11-14.", Tags: []string{"omar"}, Source: memory.Source{At: t0}}
	lead := claim{Fact: "Omar leads delivery at Fabrikam.", About: "Omar", Matter: "role", Value: "leads delivery", Kind: "stated", Asked: []string{"Who runs delivery?"}}
	away := claim{Fact: "Omar is away.", About: "Omar", Matter: "leave", Value: "away", Kind: "stated", Until: "2026-11-14"}
	leak := claim{Fact: "The wifi password is hunter22x.", About: "office", Matter: "wifi", Value: "hunter22x"}
	ask.replies = []string{reads(lead, away), reads(), reads(lead, leak), "no"}
	got, err := read(context.Background(), note)
	if err != nil || len(got.Claims) != 2 || got.Claims[0].What != "role" || got.Claims[0].Asked[0] != "Who runs delivery?" || !got.Claims[1].Until.Equal(time.Date(2026, 11, 14, 23, 59, 59, 0, time.UTC)) {
		t.Errorf("%+v, %v", got, err)
	}
	if p := ask.prompts[0]; !strings.Contains(p, "SUBJECT: omar\nWRITTEN: 2026-10-29\nNOTE:\n[1] Omar leads") {
		t.Errorf("prompt: %s", p)
	}
	// The sentences a fact comes from, and those left out and why, are read.
	if got, err := readNote(`{"note":"facts","facts":[{"fact":"Omar leads delivery.","about":"Omar","matter":"role","value":"leads delivery","kind":"stated","from":[1]}],"dropped":[{"n":2,"why":"small talk"}]}`,
		"Omar leads delivery. Thanks all.", t0, time.UTC); err != nil || len(got.Claims) != 1 || !slices.Equal(got.Claims[0].From, []int{1}) || len(got.Dropped) != 1 || got.Dropped[0] != (memory.Dropped{N: 2, Why: "small talk"}) {
		t.Errorf("sentences: %+v, %v", got, err)
	}
	for _, why := range []string{"more than facts", "a secret"} {
		if got, err := read(context.Background(), note); len(got.Claims) != 0 || got.Drop != "" || !got.Note.IsZero() || err != nil {
			t.Errorf("%s: %+v, %v", why, got, err)
		}
	}
	if _, err := read(context.Background(), note); err == nil {
		t.Error("an unreadable answer is no answer")
	}
}

func TestWhatBecomesOfANote(t *testing.T) {
	lasts := claim{Fact: "Fabrikam builds only from main.", About: "Fabrikam", Matter: "builds", Value: "only from main", Keep: "months"}
	stands := claim{Fact: "The Fabrikam move waits for Omar.", About: "Fabrikam move", Matter: "status", Value: "waits for Omar", Keep: "weeks"}
	today := claim{Fact: "The queue held 40 messages.", About: "queue", Matter: "length", Value: "40", Keep: "days"}
	day := func(n int) time.Time { return t0.Add(time.Duration(n) * 24 * time.Hour) }
	const story = "Omar and Lena talked it over at length."
	for name, c := range map[string]struct {
		in    answer
		note  string
		drop  string
		until time.Time   // of the note by itself
		fades []time.Time // of each claim
		tells int         // the claim that carries the note, from 1
	}{
		"not worth keeping":          {in: answer{Note: "nothing", Why: "a build ran"}, drop: "a build ran"},
		"no reason given":            {in: answer{Note: "nothing"}, drop: "not worth keeping"},
		"nothing but a new state":    {in: answer{Note: "nothing", Why: "it was merged", Facts: []claim{lasts}}, drop: "it was merged", fades: []time.Time{{}}},
		"facts":                      {in: answer{Note: "facts", Facts: []claim{lasts, stands, today}}, fades: []time.Time{{}, day(45), day(14)}},
		"a story with what lasts":    {in: answer{Note: "story", Keep: "days", Facts: []claim{lasts}}, until: day(14), fades: []time.Time{{}}},
		"a story with what stands":   {in: answer{Note: "story", Keep: "days", Facts: []claim{lasts, stands}}, fades: []time.Time{{}, day(45)}, tells: 2},
		"a story outlives its count": {in: answer{Note: "story", Keep: "weeks", Facts: []claim{today}}, fades: []time.Time{day(45)}, tells: 1},
		"a story of no length":       {in: answer{Note: "story"}, until: day(45)},
		"a story with a secret":      {in: answer{Note: "story", Facts: []claim{stands}}, note: "The password is hunter22x.", until: day(45), fades: []time.Time{day(45)}},
		"a procedure":                {in: answer{Note: "howto", Facts: []claim{lasts}}},
		"an answer of the old shape": {in: answer{Facts: []claim{lasts}}, fades: []time.Time{{}}},
	} {
		t.Run(name, func(t *testing.T) {
			b, _ := json.Marshal(c.in)
			text := story
			if c.note != "" {
				text = c.note
			}
			got, err := readNote(string(b), text, t0, time.UTC)
			if err != nil || got.Drop != c.drop || !got.Note.Equal(c.until) || len(got.Claims) != len(c.fades) {
				t.Fatalf("%+v, %v", got, err)
			}
			for i, x := range got.Claims {
				if !x.Fades.Equal(c.fades[i]) || strings.Contains(x.Text, text) != (i+1 == c.tells) {
					t.Errorf("claim %d: %+v", i+1, x)
				}
			}
		})
	}
}

// "Until the 14th" is so all of the 14th where the operator is, wherever that
// is, and no longer.
func TestUntilADayIsThroughThatDay(t *testing.T) {
	for _, zone := range []*time.Location{time.UTC, time.FixedZone("ahead", 14*3600), time.FixedZone("behind", -10*3600)} {
		ask := &recorder{replies: []string{reads(claim{Fact: "Omar is away.", About: "Omar", Matter: "leave", Value: "away", Kind: "stated", Until: "2026-11-14"})}}
		got, err := NoteReader(ask.ask, zone)(context.Background(), memory.MemoryEntry{Content: "Omar is away until the 14th.", Source: memory.Source{At: t0}})
		if err != nil || len(got.Claims) != 1 {
			t.Fatalf("%s: %+v, %v", zone, got, err)
		}
		until := got.Claims[0].Until
		if last := time.Date(2026, 11, 14, 23, 59, 0, 0, zone); !until.After(last) || !until.Before(last.Add(time.Minute)) {
			t.Errorf("%s: ends %s", zone, until)
		}
	}
}

// An edited message of a chat of which nobody told how many are in it.
func TestAnEditInAChatThatMayBeDirectIsNoGroups(t *testing.T) {
	for maybe, group := range map[bool]bool{true: false, false: true} {
		h, l := factsHarness(t, Config{})
		h.ask.replies = []string{reads(claim{Line: 1, Fact: "Kestrel's host is cedar.", About: "Kestrel", Matter: "host", Value: "cedar"})}
		chat := Chat{ID: "spaces/A", IsGroup: true, MaybeDirect: maybe}
		if err := h.s.Again(context.Background(), chat, msg("m1", "spaces/A", omar, "Kestrel is on cedar", t0, false)); err != nil {
			t.Fatal(err)
		}
		if len(l.said) == 0 || l.said[len(l.said)-1].Source.Group != group {
			t.Errorf("maybe direct %v: said %+v", maybe, l.said)
		}
	}
}
