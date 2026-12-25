package work_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// With KARMAX_WORK=shadow nobody claims or finishes an item, so only time can
// end one. What no message has touched for a year must not still be kept.
func TestReviewSwitchesShadowForgetsWhatNobodyFinishes(t *testing.T) {
	ctx, c := context.Background(), worktest.NewClock()
	st := worktest.Store(t, t.TempDir()+"/k.db")
	e := work.New(st, work.Options{Mode: work.Shadow, Now: c.Now, Install: "test-install"})
	const n = 3000
	for i := range n {
		if _, err := e.Create(ctx, work.Event{ID: fmt.Sprintf("ev%d", i), Kind: work.KindWork, Title: "a question", What: "asked", At: c.Now(),
			Arrival: work.Arrival{Chats: []string{"whatsapp:chat"}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	c.Add(400 * 24 * time.Hour)
	var took time.Duration
	for range 3 {
		began := time.Now()
		if _, err := e.Sweep(ctx, work.Sweep{Every: time.Minute}); err != nil {
			t.Fatal(err)
		}
		took = time.Since(began)
		c.Add(time.Minute)
	}
	var left []store.WorkItemRow
	if err := st.WorkRead(func(tx *store.WorkTx) (err error) { left, err = tx.Items(store.WorkItemFilter{}); return }); err != nil {
		t.Fatal(err)
	}
	t.Logf("one sweep of %d quiet items took %v", len(left), took)
	if len(left) > 0 {
		t.Fatalf("%d of %d items nobody touched for 400 days are still kept", len(left), n)
	}
}
