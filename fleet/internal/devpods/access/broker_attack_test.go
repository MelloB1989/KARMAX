package access

// Attacker (P4, PLAN.md A1-A7) against the broker's authorization, as the
// non-owner's view. agent-09's broker_test.go already proves most of this; these
// restate the attacker's attempts in one place and add A3 (an admin, and the
// marshalled Access, must carry no value). All must be refused.

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

func TestAttackBrokerAuthz(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()

		// A1: a guessed chat id nobody owns -> nobody is asked.
		refused(t, <-f.start(t.Context(), "zzz-guessed", "github", ""), "not connected")

		// Set up ann's chat "a" with one connected client and an offer.
		leave := f.Connect("a", "ann", "pc1")
		if err := f.Offer("a", "ann", github); err != nil {
			t.Fatal(err)
		}
		got := f.start(t.Context(), "a", "github", "")
		id := f.openID(t, "a")

		// A2: another login (bob) answering ann's open request.
		is(t, f.Answer("a", "bob", id, values(other)), ErrNoClient)
		// an empty login is nobody.
		is(t, f.Answer("a", "", id, values(other)), ErrNoClient)
		// A5: the owner, but a guessed/foreign ask id -> not open here.
		is(t, f.Answer("a", "ann", "deadbeefdeadbeefdeadbeefdeadbeef", values(other)), ErrOver)
		// A1b: bob cannot answer on his own chat an id that lives on ann's.
		defer f.Connect("b", "bob", "pc2")()
		is(t, f.Answer("b", "bob", id, values(other)), ErrOver)

		// The real owner answers; the asker gets exactly that.
		if err := f.Answer("a", "ann", id, values(token)); err != nil {
			t.Fatal(err)
		}
		if r := <-got; r.err != nil || r.values["token"] != token {
			t.Fatalf("owner's answer did not arrive: %v", r.err)
		}

		// A3: the record is readable (an admin may see it), but it is only a
		// record: no value is in Access, nor in its JSON.
		acc := f.Access("a")
		for _, r := range acc.Record {
			_ = r // Record has no value field by type; nothing to leak here.
		}
		blob, _ := json.Marshal(acc)
		if strings.Contains(string(blob), token) {
			t.Fatalf("a value leaked through Access: %s", blob)
		}

		leave()
		// A7: an old stream (client gone) cannot answer any more.
		is(t, f.Answer("a", "ann", id, values(token)), ErrNoClient)
	})
}

func TestAttackLateAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		if err := f.Offer("a", "ann", github); err != nil {
			t.Fatal(err)
		}
		got := f.start(t.Context(), "a", "github", "")
		id := f.openID(t, "a")
		// A6: an answer after the window has closed is too late.
		time.Sleep(devpods.AskWait + time.Second)
		synctest.Wait()
		is(t, f.Answer("a", "ann", id, values(token)), ErrOver)
		if r := <-got; r.err == nil {
			t.Fatalf("a request that nobody answered in time must refuse, got %v", r.values)
		}
	})
}
