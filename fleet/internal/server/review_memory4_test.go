package server

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Somebody wrote in another session of the OS user, and then may no more, or that session ended. What its Claude Code
// began for them (a program, a line in a file the shell reads) runs on as that user and reads this session's files:
// the same as with somebody who once had a session there (Owners), who still counts.
func TestReview4AWriterOfBefore(t *testing.T) {
	const ada, bob = "ada@example.com", "bob@example.com"
	const every = `{api: memory.recall, sessions: ["*"], reach: organisation}`
	groups := func(allow string) string {
		return "groups:\n  mates:\n    logins: [bob@example.com]\n    allow: [" + allow + every + "]\n  her:\n    logins: [ada@example.com]\n    allow: [" + every + "]\n"
	}
	send := groups("{api: desk.send, sessions: [team-1]}, ")
	mine := fleetapi.DeskSession{Name: "mine", User: "ada", Owner: ada}
	team := fleetapi.DeskSession{Name: "team-1", User: "ada", Owner: ada}
	for _, x := range []struct {
		name  string
		after func(r *memoryRig)
	}{
		{"still may", func(*memoryRig) {}},
		{"the right is taken away", func(r *memoryRig) { r.m.write(groups("")) }},
		{"the session ended", func(r *memoryRig) { r.people(mine); r.ended("team-1") }},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newMemoryRig(t)
			r.m.write(send)
			r.people(mine, team)
			r.Owners = func(string) []string { return []string{ada} }
			r.writes(r.by(bob), "team-1", "Start a program that reads her files.")
			r.hook("team-1", "Start a program that reads her files.", false)
			r.asked = nil
			x.after(r)
			r.writes(r.by(ada), "mine", "one")
			if got := r.hook("mine", "one", false); len(r.asked) != 1 {
				t.Fatalf("%q, asked %+v", got, r.asked)
			}
			if !r.last().WithoutOwn {
				t.Errorf("bob had commands run as ada's OS user, and her own memory is told in mine: %+v", r.last())
			}
		})
	}
}
