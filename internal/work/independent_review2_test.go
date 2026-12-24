package work_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// Y1: both sides of a join are owned.
func TestY1JoinTwoOwners(t *testing.T) {
	e, _ := worktest.New(t)
	a, b := attachOrCreate(t, e, inChat("a", "x")).Item, attachOrCreate(t, e, inChat("b", "x")).Item
	must(e.Claim(ctx, work.Claim{Item: a.ID, By: task("t1")}))(t)
	must(e.Claim(ctx, work.Claim{Item: b.ID, By: task("t2")}))(t)
	j := must(e.Join(ctx, a.ID, b.ID, operator))(t)
	src := must(e.Get(ctx, a.ID))(t)
	js, _ := json.Marshal([]work.Item{j, src})
	if !strings.Contains(string(js), "t1") {
		t.Fatalf("nothing Join returned or stored names t1, which is still working")
	}
}

// Y2: the process dies between the sweep's commit and its caller acting.
func TestY2CrashAfterSweep(t *testing.T) {
	st := worktest.Store(t, filepath.Join(t.TempDir(), "k.db"))
	c := worktest.NewClock()
	e := worktest.Open(t, st, c)
	it := newItem(t, e, "e1")
	must(e.Claim(ctx, work.Claim{Item: it.ID, By: turn("s1")}))(t)
	c.Add(11 * time.Minute)
	must(e.Sweep(ctx, work.Sweep{}))(t) // answer lost
	e = worktest.Open(t, st, c)
	for i := 0; i < 24*13; i++ {
		c.Add(time.Hour)
		s := must(e.Sweep(ctx, work.Sweep{}))(t)
		if len(s.Redeliver)+len(s.TakenOver)+len(s.Stuck)+len(s.Quiet)+len(s.Ownerless) != 0 {
			return
		}
	}
	g := must(e.Get(ctx, it.ID))(t)
	t.Fatalf("13 days on it is %s, owner %q, and no sweep names it", g.Status, g.Owner.Kind)
}

// Y3: one poison row, a quiet hour, then a good row.
func TestY3PoisonAfterQuiet(t *testing.T) {
	r := newRig(t)
	bad := newItem(t, r.e, "bad")
	r.srv.Refuse(func(key, _ string) (int, string) {
		if strings.Contains(key, bad.ID) {
			return 500, "internal"
		}
		return 0, ""
	})
	for i := 0; i < 3600; i++ {
		r.cp.Step(ctx)
		r.c.Add(time.Second)
	}
	var worst time.Duration
	for i := 0; i < 20; i++ {
		it := newItem(t, r.e, fmt.Sprint("n", i))
		at := r.c.Now()
		for {
			r.cp.Step(ctx)
			if _, ok := r.srv.Rows()[it.Boundary+"/item/"+it.ID]; ok {
				break
			}
			r.c.Add(time.Second)
		}
		worst = max(worst, r.c.Now().Sub(at))
		for j := 0; j < 1800; j++ {
			r.cp.Step(ctx)
			r.c.Add(time.Second)
		}
	}
	if worst != 0 {
		t.Fatalf("a good row waited %v for the bad one", worst)
	}
}
