package chatmemory

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"go.uber.org/zap"
)

const addFennel = `{"ops":[{"op":"add","fact":"The Fennel project ships on Monday.","subject":"Fennel","lines":["m1"],"audience":"shared"}]}`

// Several is kept with the note and lets it be opened to everybody, so it needs
// a space that says it is of several people. One that says nothing, or says it
// in the older word for a direct chat, may be one.
func TestReviewASpaceThatDoesNotSayIsNotOfSeveral(t *testing.T) {
	for kind, want := range map[string]bool{"SPACE": true, "GROUP_CHAT": true, "DIRECT_MESSAGE": false, "": false, "SPACE_TYPE_UNSPECIFIED": false, "DM": false} {
		api := newChatAPI()
		api.spaces[work] = []gchat.Space{{Name: "spaces/X", Type: kind, LastActive: t0.Add(time.Minute)}}
		api.msgs[work+"|spaces/X"] = []gchat.Message{{Name: "spaces/X/messages/1", Space: "spaces/X", Text: "The Fennel project ships on Monday.", Sender: "users/300", SenderName: "Asha", SenderType: "HUMAN", Created: t0.Add(time.Minute)}}
		h := newHarness(t, Config{})
		h.ask.replies = []string{addFennel}
		s := New(Config{Name: "gchat-memory", Service: "Google Chat", Tag: "gchat", Operator: "Quinn", Since: t0.Add(-time.Hour), Location: time.UTC,
			Audience: func(context.Context, memory.MemoryEntry, AudienceClaim) {}}, gchatRoom{NewGChat(api, accounts(work), zap.NewNop())}, h.mem, memCursors{},
			func(Chat, string, time.Time) bool { return false }, h.ask.ask, zap.NewNop())
		if _, err := s.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.mem.writes) != 1 {
			t.Fatalf("%q: %+v", kind, h.mem.writes)
		}
		if got := h.mem.writes[0].Source.Several; got != want {
			t.Errorf("a space of type %q: several is %v, want %v", kind, got, want)
		}
	}
}

// The decision model is asked once all of a batch is stored: what it costs in
// time is then never taken from a correction that still waits.
func TestReviewABatchIsStoredBeforeAnybodyIsAsked(t *testing.T) {
	var h *harness
	var had []int
	h = newHarness(t, Config{Audience: func(context.Context, memory.MemoryEntry, AudienceClaim) { had = append(had, len(h.mem.writes)) }})
	h.says(t, true, `{"ops":[{"op":"add","fact":"The Fennel project ships on Monday.","subject":"Fennel","audience":"shared"},{"op":"add","fact":"The Anise invoice is late.","subject":"Anise","audience":"shared"}]}`)
	if len(had) != 2 || had[0] != 2 {
		t.Errorf("stored when each fact was asked about: %v, want both each time", had)
	}
}

// A space or a group can be two people, or the operator alone: where the roster
// says who is in it, that counts, as it does for claims (learn).
func TestReviewASpaceOfTwoIsNotOfSeveral(t *testing.T) {
	for name, room := range map[string]struct {
		members []string
		want    bool
	}{"two": {[]string{"me", "asha"}, false}, "the operator alone": {[]string{"me"}, false}, "three": {[]string{"me", "asha", "ravi"}, true}} {
		h, _ := asksAudience(t)
		h.src.chats = []Chat{{ID: "c1", Name: "Fennel", IsGroup: true, LastMessageAt: t0.Add(time.Minute)}}
		h.src.msgs["|c1"] = []Message{msg("1", "c1", "asha", "The Fennel project ships on Monday.", t0.Add(time.Minute), false)}
		h.ask.replies = []string{addFennel}
		h.s.src = rosterSource{h.src, &memory.Room{Members: room.members}}
		if _, err := h.s.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.mem.writes) != 1 || h.mem.writes[0].Source.Several != room.want {
			t.Errorf("%s: %+v, want several %v", name, h.mem.writes, room.want)
		}
	}
}

// gchatRoom says that three people are in every space: without a roster no
// space is of several.
type gchatRoom struct{ Source }

func (gchatRoom) Readers(context.Context, Chat) (memory.Room, bool) {
	return memory.Room{Members: []string{"users/100", "users/300", "users/400"}}, true
}
