package server

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The slots of an agent are in one container, so whoever steers one of them
// counts for the others. Whoever writes to the lead of another project words
// the briefs that this lead gives, to the same agents: their work reads the
// transcript of the slot beside it as well.
func TestReviewWhoWritesToAnotherLeadCounts(t *testing.T) {
	for name, task := range map[string]ledger.Task{
		"a person's task": {ID: "T", Agent: "agent-07:2", Assigner: "ada@example.com/laptop", Given: "nADA"},
		"a lead's task":   {ID: "T", Agent: "agent-07:2", Assigner: "lead-shop"},
	} {
		for rule, none := range map[string]bool{
			`{api: desk.send, projects: [other]}`:          true,
			`{api: desk.answer, sessions: [lead-other]}`:   true,
			`{api: desk.send, sessions: [chat-of-theirs]}`: false,
		} {
			p := newPeopleRig(t, peopleGroups+"  w:\n    logins: [carol@example.org]\n    allow: ["+rule+"]\n")
			if len(p.Groups.now()["w"].Allow) != 1 {
				t.Fatal("the group does not count")
			}
			if who, err := p.worker(task); (err != nil) != none {
				t.Errorf("%s, carol has %s and no right to memory: asked as %+v, %v", name, rule, who, err)
			}
		}
	}
}
