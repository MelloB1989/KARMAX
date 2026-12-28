package server

import (
	"context"
	"io"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Whoever may write in another session of the same OS user has its AI run commands there, and those read the files of
// this one. It is one owner's, so neither the owners nor user: say that anybody shares it.
func TestReview3AWriterInAnotherSessionOfTheOSUser(t *testing.T) {
	const ada = "ada@example.com"
	for name, group := range map[string]string{
		"desk.send":   `allow: [{api: desk.send, sessions: ["team-*"]}, {api: memory.recall, sessions: ["*"], reach: own}]`,
		"desk.answer": `allow: [{api: desk.answer, sessions: ["team-*"]}, {api: memory.recall, sessions: ["*"], reach: own}]`,
	} {
		r := newMemoryRig(t)
		r.m.write("groups:\n  mates:\n    logins: [bob@example.com]\n    " + group + `
  her:
    logins: [ada@example.com]
    allow: [{api: memory.recall, sessions: ["*"], reach: organisation}]
`)
		r.people(fleetapi.DeskSession{Name: "mine", User: "ada", Owner: ada}, fleetapi.DeskSession{Name: "team-1", User: "ada", Owner: ada})
		r.Owners = func(string) []string { return []string{ada} }
		r.writes(r.by(ada), "mine", "one")
		if r.hook("mine", "one", false); len(r.asked) != 1 {
			t.Fatalf("%s: asked %+v", name, r.asked)
		}
		if !r.last().WithoutOwn {
			t.Errorf("%s: bob has team-1 run commands as ada's OS user, and her own memory is told in mine: %+v", name, r.last())
		}
	}
}

// fleetd's leads find by a type assertion what their desk can do besides (daemon's leadCloser, trustDesk and
// skillDesk). The desk that notes what is told must still be able to, or no lead's conversation is kept, resumed or ended.
func TestReview3TheLeadsDeskCanDoWhatItCould(t *testing.T) {
	type closer interface {
		Screen(ctx context.Context, name string, lines int) (string, error)
		CopyTranscript(ctx context.Context, user, id string, w io.Writer) error
		EndedByHand(name string) bool
		Resumable(user, id string) (bool, error)
		End(ctx context.Context, name string) error
		Running(ctx context.Context, name string) bool
	}
	type skills interface {
		InstallSkill(ctx context.Context, user, name string, body []byte) error
	}
	dk := desk.New("none", t.TempDir())
	dk.Told = newMemoryRig(t).Told
	noted := any(dk) // nothing stands before it any more
	if _, ok := any(dk).(closer); !ok {
		t.Fatal("desk.Manager is no leadCloser")
	}
	if _, ok := noted.(closer); !ok {
		t.Error("a closed project's lead is neither kept nor ended, and a reopened one not resumed")
	}
	if _, ok := any(dk).(skills); !ok {
		t.Fatal("desk.Manager is no skillDesk")
	}
	if _, ok := noted.(skills); !ok {
		t.Error("a lead gets no skill installed")
	}
}
