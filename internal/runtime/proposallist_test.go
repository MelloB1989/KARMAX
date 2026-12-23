package runtime

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

func TestProposalListShowsPendingByDefaultAndChangesNothing(t *testing.T) {
	db := testStore(t)
	for id, status := range map[string]string{"p1": "pending", "p2": "rejected"} {
		if err := db.CreateProposal(store.StoredProposal{ID: id, Title: "Free disk space", Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	open := func(context.Context) bool { return false }
	list := func(in map[string]any) map[string]any {
		t.Helper()
		res, err := (&proposalListTool{store: db, refuse: open}).Execute(context.Background(), in)
		if err != nil || res.IsError {
			t.Fatalf("list: %v %s", err, res.Error)
		}
		return res.Output.(map[string]any)
	}
	out := list(map[string]any{})
	rows := out["proposals"].([]map[string]any)
	if out["total"] != 1 || len(rows) != 1 || rows[0]["id"] != "p1" || rows[0]["age"] == "" {
		t.Errorf("default list = %+v", out)
	}
	if out = list(map[string]any{"status": "all"}); out["total"] != 2 {
		t.Errorf("all = %+v", out)
	}
	if out = list(map[string]any{"older_than": "7d"}); out["total"] != 0 {
		t.Errorf("older than a week = %+v", out)
	}
	if out = list(map[string]any{"newer_than": "36h"}); out["total"] != 1 {
		t.Errorf("newer than 36h = %+v", out)
	}
	for _, bad := range []map[string]any{{"status": "open"}, {"older_than": "soon"}, {"older_than": "-2d"}} {
		if res, _ := (&proposalListTool{store: db, refuse: open}).Execute(context.Background(), bad); !res.IsError {
			t.Errorf("%v was accepted", bad)
		}
	}
	if p, _ := db.GetProposal("p1"); p.Status != "pending" {
		t.Errorf("listing changed a proposal: %+v", p)
	}
}
