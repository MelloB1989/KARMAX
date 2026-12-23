package selfcare

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

func TestOnlyTheOperatorsYesToTheRevisionCounts(t *testing.T) {
	st := worktest.Store(t, filepath.Join(t.TempDir(), "k.db"))
	rev, other := strings.Repeat("a1", 20), strings.Repeat("b2", 20)
	n := 0
	put := func(kind, action, status, by string) {
		n++
		id := fmt.Sprint("p", n)
		if err := st.CreateProposal(store.StoredProposal{ID: id, AgentID: "main", Kind: kind, Title: "t", ProposedAction: action, Status: "pending"}); err != nil {
			t.Fatal(err)
		}
		if status != "pending" {
			if won, err := st.DecideProposalIfPending(id, status, "", by); err != nil || !won {
				t.Fatal(won, err)
			}
		}
	}
	ask := func(rev string, now time.Time) bool {
		at, ok, err := ShipApproved(st, rev, now)
		if err != nil {
			t.Fatal(err)
		}
		if ok && time.Since(at) > time.Minute {
			t.Errorf("approved at %s", at)
		}
		return ok
	}
	now := time.Now()
	put(ShipApproval, "karmax-ship ship "+rev, "pending", "")
	put(ShipApproval, "karmax-ship ship "+rev, "rejected", "")
	put(ShipApproval, "karmax-ship ship "+rev, "approved", "policy (act, then report)")
	put(ShipApproval, "karmax-ship ship "+rev, "approved", "somebody else")
	put("message", "karmax-ship ship "+rev, "approved", "")
	put(ShipApproval, "karmax-ship ship "+other, "approved", "")
	put(ShipApproval, "karmax-ship ship "+rev[:12], "approved", "")
	if ask(rev, now) || ask(rev[:12], now) || ask("", now) || ask("HEAD", now) {
		t.Error("taken as approved")
	}
	put(ShipApproval, "Run karmax-ship ship "+rev+" --item w_1.", "approved", "")
	if !ask(rev, now) {
		t.Error("the operator's yes was not found")
	}
	if ask(rev, now.Add(8*24*time.Hour)) {
		t.Error("a yes of last week still counts")
	}
}

func TestAShipPausesForAsLongAsItSays(t *testing.T) {
	dir, now := t.TempDir(), time.Unix(1_800_000_000, 0)
	put := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "ship-paused"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if ShipPauses(dir, now) {
		t.Error("paused by nothing")
	}
	for s, want := range map[string]bool{fmt.Sprintln(now.Unix() + 60): true, fmt.Sprintln(now.Unix() - 1): false,
		fmt.Sprintln(now.Unix() + 7200): false, "": false, "soon": false} {
		if put(s); ShipPauses(dir, now) != want {
			t.Errorf("%q: paused = %v", s, !want)
		}
	}
}
