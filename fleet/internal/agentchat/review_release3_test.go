package agentchat

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// A message of a file alone, by somebody else than the chat's owner, is theirs: the turn that answers it reads what they
// may read, and the agent is told who sent it.
func TestReview3AFileAloneHasItsWriter(t *testing.T) {
	r, why := newRig(t), error(nil)
	h := withFiles(r, &why)
	id := openWith(r, "one")
	r.step(1)
	h.finish(Seen{State: "done", Text: "seen"})
	r.step(1)
	bob := Writer{Login: "bob", Device: "n2", Person: who.Person{Name: "Bob Example", Email: "bob@example.org", Login: "bob"}}
	if _, err := r.Send(id, "", bob, "", r.now, func() error { return nil }, pic); err != nil {
		t.Fatal(err)
	}
	c, _ := r.Get(id)
	if as := c.askers(); len(as) != 2 || as[1].Owner != "bob" || as[1].Device != "n2" || c.Others[0].ID != c.Said {
		t.Errorf("who asks: %+v", as)
	}
	r.step(1)
	prompt := h.finish(Seen{State: "done", Text: "seen"})
	last := prompt[len(prompt)-1]
	if by, _, _ := strings.Cut(last, "\n"); !strings.HasPrefix(by, "From: Bob Example ") || !strings.Contains(last, "./files/"+pic.ID+"/a_b.png") {
		t.Errorf("%q", last)
	}
}
