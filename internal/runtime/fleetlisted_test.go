package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A code is in none of the texts that the fleet's list has or will have, in
// whatever way of writing it.
func TestACodeIsDrawnThatNoListedTextHas(t *testing.T) {
	p := store.StoredProposal{ID: "p", Title: "pay 5"}
	now := time.Now()
	k := newCodeKeeper()
	first := k.codeFor(p, now)
	for name, text := range map[string]string{
		"as it is": "it says " + first + ".", "small": strings.ToLower(first), "in a word": "xx" + first + "yy",
		"with gaps": strings.Join(strings.Split(first, ""), " - "),
	} {
		k.forget()
		reads := 0
		k.lists(func() ([]string, error) { reads++; return []string{"nothing", text}, nil })
		if code := k.codeFor(p, now); code == first || code == "" || reads != 2 {
			t.Errorf("%s: %q was drawn after %q, %d reads", name, code, first, reads)
		}
	}
	k.forget()
	k.lists(func() ([]string, error) { return nil, errors.New("no") })
	if code := k.codeFor(p, now); k.by[p.ID] == nil || k.by[p.ID].named.IsZero() {
		t.Errorf("%q is good though nobody knows where else it stands", code)
	}
}

// A text that comes while a code is drawn is seen by one of the two.
func TestATextThatComesWhileACodeIsDrawnHoldsNone(t *testing.T) {
	p := store.StoredProposal{ID: "p", Title: "pay 5"}
	now := time.Now()
	k := newCodeKeeper()
	first := k.codeFor(p, now)
	k.forget()
	once := sync.Once{}
	k.lists(func() ([]string, error) {
		once.Do(func() { k.Listed("it says " + first) }) // stored after this reading, and before the code is given
		return nil, nil
	})
	if code := k.codeFor(p, now); code == first {
		t.Error("a listed text has the code")
	}
}

func TestTheTextsOfTheListAreThoseThatWaitAndTheLateOnes(t *testing.T) {
	c := newChat(t)
	c.pending("waits", "action of waits", 90*24*time.Hour)
	c.pending("late", "action of late", 90*24*time.Hour)
	c.pending("old", "action of old", 90*24*time.Hour)
	for _, id := range []string{"late", "old"} {
		if won, err := c.db.DecideProposalIfPending(id, "rejected", "reason of "+id, "fleet: "+id+"@example.com"); err != nil || !won {
			t.Fatal(won, err)
		}
	}
	if _, err := c.db.DB().Exec("UPDATE proposals SET decided_at = ? WHERE id = 'old'", time.Now().Add(-30*24*time.Hour).UTC().Format(time.DateTime)); err != nil {
		t.Fatal(err)
	}
	texts, err := c.db.ListedTexts()
	all := strings.Join(texts, "\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{"Delete waits", "action of waits", "action of late", "reason of late", "late@example.com", "deleting data"} {
		if !strings.Contains(all, must) {
			t.Errorf("%q is not among them", must)
		}
	}
	if strings.Contains(all, "of old") {
		t.Error("one that is on no list any more is among them")
	}
}

// A new text with an open code in it voids that code alone, and the next yes
// gets the operator's chat a new one.
func TestAListedTextVoidsTheCodeInIt(t *testing.T) {
	for _, where := range []string{"title", "reason", "action", "floor", "name", "no"} {
		t.Run(where, func(t *testing.T) {
			c := newChat(t)
			wanted, other := c.pending("v-a", "pay 5", time.Hour), c.pending("v-b", "pay 6", time.Hour)
			code, others := shownCode(c, wanted), shownCode(c, other)
			q := store.StoredProposal{ID: "v-c", Title: "Reply", ProposedAction: "say hello"}
			words := "it is x" + strings.ToLower(code) + "x"
			reason, by := "not now", api.FleetPerson{Login: "asha@example.com"}
			switch where {
			case "title":
				q.Title = words
			case "reason":
				q.Summary = words
			case "action":
				q.ProposedAction = words
			case "floor":
				q.Floor = words
			case "name":
				by.Name = words
			case "no":
				reason = words
			}
			if err := c.db.CreateProposal(q); err != nil {
				t.Fatal(err)
			}
			if where == "name" || where == "no" {
				if !approvalCodes.open(wanted) {
					t.Fatal("void too early")
				}
				q = c.get(q.ID)
				if status, body := review3Door(t, c)("POST", "/"+q.ID+"/decision", map[string]any{"approve": false, "seen": q.Hash(), "reason": reason, "by": by}); status != 200 {
					t.Fatal(status, body)
				}
			}
			if approvalCodes.open(wanted) || !approvalCodes.open(other) {
				t.Fatalf("open: the one named %v, the other %v", approvalCodes.open(wanted), approvalCodes.open(other))
			}
			if err := c.m.fleetCode(wanted, code, "omar@example.com"); err == nil {
				t.Error("the void one is taken")
			}
			next := approvalCodes.given(wanted.ID)
			if next == code || !approvalCodes.open(wanted) || !strings.HasSuffix(c.sent[len(c.sent)-1], "\nReply: yes "+next) {
				t.Fatalf("no new code: %q after %q, %q", next, code, c.sent[len(c.sent)-1])
			}
			if err := c.m.fleetCode(wanted, next, "omar@example.com"); err != nil {
				t.Errorf("the new one: %v", err)
			}
			if err := c.m.fleetCode(other, others, "omar@example.com"); err != nil {
				t.Errorf("the other's: %v", err)
			}
		})
	}
}

// Whoever asks through a fleetd is named, as one who says yes is.
func TestTheChatIsToldWhoAskedForTheCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("who", "pay 5", time.Hour)
	status, body := review3Door(t, c)("POST", "/"+p.ID+"/decision", map[string]any{"code_only": true, "seen": p.Hash(), "by": api.FleetPerson{Login: "asha@example.com", Name: "Asha\nExample"}})
	if len(c.sent) != 1 || !strings.Contains(c.sent[0], "asha@example.com (Asha Example) asked to approve it from the fleet's list") || !approvalCodes.open(p) {
		t.Errorf("%d %s, sent %q", status, body, c.sent)
	}
	q := c.pending("nobody", "pay 6", time.Hour)
	_ = c.m.fleetCode(q, "", "")
	if len(c.sent) != 2 || !strings.Contains(c.sent[1], "somebody asked to approve it") {
		t.Errorf("%q", c.sent)
	}
}

// A person at their limit takes none of the places of everybody.
func TestOnesOwnPlacesAreLookedAtFirst(t *testing.T) {
	c := newChat(t)
	p := c.pending("own", "pay 5", time.Hour)
	wrong := wrongOnes(shownCode(c, p), fleetGuessesEach+1)
	for _, g := range wrong[:fleetGuessesEach] {
		_ = c.m.fleetCode(p, g, "asha@example.com")
	}
	// Everybody's places cannot be read now, so whoever asks for one first hears that.
	if _, err := c.db.DB().Exec("CREATE TRIGGER shut BEFORE INSERT ON kv_memory WHEN NEW.grp = '" + fleetGuessGroup + "' BEGIN SELECT RAISE(ABORT, 'shut'); END"); err != nil {
		t.Fatal(err)
	}
	if err := c.m.fleetCode(p, wrong[fleetGuessesEach], "asha@example.com"); !errors.Is(err, errFleetClosedFor) {
		t.Errorf("a place of everybody's was asked for: %v", err)
	}
	if err := c.m.fleetCode(p, wrong[0], "omar@example.com"); err == nil {
		t.Error("counted nowhere")
	}
	if own, err := c.db.KVList(fleetGuessGroup + ":omar@example.com"); err != nil || len(own) != 0 {
		t.Errorf("one that was not taken counts as theirs: %v %v", own, err)
	}
}

// What a tool of a workflow hands over, the run says nothing more to either.
func TestAToolsHandoverSettlesTheRun(t *testing.T) {
	w := &wasmKit{rt: &KarmaxRuntime{log: zap.NewNop(), cfg: &config.KarmaxConfig{}}, loop: "chat"}
	run, next := &loopRunState{}, &loopRunState{}
	w.run.Store(run)
	tool, other := w.ForTool(context.Background()).(*wasmKit), w.ForTool(context.Background()).(*wasmKit)
	w.run.Store(next) // the tool is slow, and another run goes on
	tool.base().run.handedTo("t1")
	if tool.unsettled("send") == nil || run.refusal("send") == nil {
		t.Error("it is not settled for the tool and the run it was called in")
	}
	if next.refusal("send") != nil || other.unsettled("send") != nil {
		t.Error("another run is settled with it")
	}
	next.gaveUp("no")
	if other.unsettled("send") == nil {
		t.Error("a tool speaks for a run that is settled")
	}
}
