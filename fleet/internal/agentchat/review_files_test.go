package agentchat

import (
	"context"
	"io"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// A chat that moves to a new container needs all its files again. The one that the new message waits for comes first:
// a turn's start has five minutes, and old files that take them must not make the new message fail (after ten).
func TestReviewTheNewMessagesFileComesFirst(t *testing.T) {
	r, why := newRig(t), error(nil)
	h := withFiles(r, &why)
	id := openWith(r, "one")
	r.step(1)
	h.finish(Seen{State: "done", Text: "seen"})
	r.step(1)
	later := pic
	later.ID = "f-" + "ffffffffffffffffffffffffffffffff"
	h.mu.Lock()
	h.laid = nil // the container is made anew
	h.mu.Unlock()
	var asked []string
	file := r.File
	r.File = func(ctx context.Context, f string) (io.ReadCloser, error) {
		asked = append(asked, f)
		return file(ctx, f)
	}
	if _, err := r.Send(id, "two", Writer{Login: "ada", Person: who.Person{Login: "ada"}}, "", r.now, func() error { return nil }, []fleetapi.ChatFile{later}...); err != nil {
		t.Fatal(err)
	}
	r.step(1)
	if len(asked) == 0 || asked[0] != later.ID {
		t.Errorf("fetched in the order %v; want %s first", asked, later.ID)
	}
}
