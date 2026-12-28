package memsuggest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
)

// The decision model is given the fact and who was there, not what else was
// said in the chat.
func TestReviewOnlyTheFactIsSent(t *testing.T) {
	var sent string
	ask := func(_ context.Context, state any, _ jev.Questions) (*jev.Result, error) {
		b, err := json.Marshal(state)
		sent = string(b)
		return nil, err
	}
	s := Setting{Open: true, Candidates: []Person{{ID: "ram", Name: "Ram Example", Present: true}}}
	Ask(context.Background(), ask, s, Asked{Fields: "The Fennel project ships on Monday.", Said: []Said{
		{Writer: "ram", Text: "Fennel ships on Monday."}, {Writer: "ram", Text: "Asha and I are splitting up, by the way."}}})
	if !strings.Contains(sent, "The Fennel project") || !strings.Contains(sent, "Ram Example") {
		t.Fatalf("sent: %s", sent)
	}
	if strings.Contains(sent, "splitting up") {
		t.Errorf("what else was said is sent too: %s", sent)
	}
}

// What a message says beside the fact is masked on its way, as reflex does it.
func TestReviewASecretInAMessageIsMasked(t *testing.T) {
	b, err := json.Marshal(state(Setting{}, Asked{Fields: "Fennel ships on Monday.", Said: []Said{{Text: "Fennel ships on Monday, the password is Tr0ub4dor&3xyz"}, {Text: "ghp_" + strings.Repeat("a1B2", 9)}}}))
	if err != nil {
		t.Fatal(err)
	}
	now, err := safety.MaskJSONForSending(b, true)
	if err != nil || strings.Contains(string(now), "Tr0ub4dor") || strings.Contains(string(now), "a1B2a1B2") {
		t.Errorf("%v %s", err, now)
	}
}

// heard records that the fact of a note was also heard elsewhere.
func (r *rig) heard(id, text string, src memory.Source) {
	r.t.Helper()
	raw, err := json.Marshal(src)
	if err != nil {
		r.t.Fatal(err)
	}
	doc := sha256.Sum256([]byte("main\n" + id)) // as memory's docKey
	if err := r.Store.AddMemorySources([]store.MemorySourceRow{{ID: "also-" + id, Namespace: "main", Doc: hex.EncodeToString(doc[:16]), Fact: memory.FactHash(text),
		Audience: src.Audience, Source: string(raw), At: time.Now().UnixMilli()}}); err != nil {
		r.t.Fatal(err)
	}
}

// A yes falls under every refusal of an opening, also when what the note is
// from became known only after it was listed.
func TestReviewAYesFallsUnderEveryRefusal(t *testing.T) {
	const text = "The Fennel project ships on Monday."
	direct := memory.ChatSource("gchat", "", "spaces/dm", "", "m9", time.Now())
	unknown := memory.Source{Channel: "memory-move"}
	for name, src := range map[string]memory.Source{"direct": direct, "not recorded": unknown} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.keep(text, group())
			r.decided(text, forAll)
			s := r.list("Fennel")[0]
			r.heard(s.line.ID, text, src)
			if _, err := r.Answer(r.ctx, s.Number, true, "ram"); err == nil || len(r.shared()) > 0 {
				t.Errorf("heard after it was listed: %v, shared %+v", err, r.shared())
			}
			r = newRig(t)
			r.keep(text, src)
			r.decided(text, forAll)
			r.list()
		})
	}
}

// The numbers of the others do not move when one is answered.
func TestReviewAYesHitsTheNoteThatWasRead(t *testing.T) {
	r := newRig(t)
	for _, text := range []string{"Fennel one ships on Monday.", "Anise two ships on Tuesday.", "Dill three ships on Friday."} {
		r.keep(text, group())
		r.decided(text, forAll)
	}
	all := r.list("Fennel", "Anise", "Dill")
	if _, err := r.Answer(r.ctx, all[0].Number, false, "ram"); err != nil {
		t.Fatal(err)
	}
	r.list(all[1].Text, all[2].Text)
	if _, err := r.Answer(r.ctx, all[2].Number, true, "ram"); err != nil {
		t.Fatal(err)
	}
	if got := r.shared(); len(got) != 1 || got[0].Origin != all[2].line.ID {
		t.Errorf("%+v, want %s", got, all[2].line.ID)
	}
	if _, err := r.Answer(r.ctx, all[2].Number, true, "ram"); err == nil {
		t.Error("a second yes")
	}
}
