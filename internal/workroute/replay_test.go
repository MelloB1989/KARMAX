package workroute

import (
	"fmt"
	"testing"
	"time"
)

// week is a made-up week of two companies: busy chats that come back to a
// matter, alarms, pull requests and mails. The right item of each step is the
// first step of its matter; the model is recorded as knowing the matter, and
// picking the item with its newest message.
func week() (steps []*step, right []int) {
	add := func(matter int, s *step) {
		if matter < 0 {
			matter = len(steps)
		} else {
			for i := range steps {
				if right[i] == matter {
					s.chose(i, .93)
				}
			}
		}
		steps, right = append(steps, s), append(right, matter)
	}
	for d := range 5 {
		for c, company := range []string{"acme", "globex"} {
			ops, first := fmt.Sprintf("wa:%s/ops", company), len(steps)
			gap := 40 * time.Minute
			if c == 0 {
				gap = 13 * time.Hour
			}
			add(-1, say(ops, "Asha", fmt.Sprintf("day %d: the %s delivery is short", d, company), gap))
			for i := range 14 { // more messages than an open chat item may hold
				s := say(ops, []string{"Ravi", "Asha"}[i%2], fmt.Sprintf("day %d: box %d of the delivery", d, i), 90*time.Second)
				if i%5 == 4 {
					s.after = 20 * time.Minute
				}
				add(first, s)
			}
			// The same matter after lunch, which is a quiet gap.
			add(first, say(ops, "Asha", fmt.Sprintf("day %d: the delivery is complete now", d), 5*time.Hour))
			add(-1, say(fmt.Sprintf("alarm:%s/disk%d", company, d), "", "disk is ALARM", 3*time.Minute))
			pr := len(steps)
			add(-1, say(fmt.Sprintf("gh:%s/web#%d", company, 10+d), "one", fmt.Sprintf("Change %d", d), 3*time.Minute))
			add(pr, say(fmt.Sprintf("gh:%s/web#%d", company, 10+d), "two", fmt.Sprintf("Change %d", d), 3*time.Minute))
			add(-1, say(fmt.Sprintf("mail:%s/t%d", company, d), "Jonas", fmt.Sprintf("Invoice %d", 100+d), 9*time.Minute))
		}
	}
	return steps, right
}

type tally struct{ together, wrong, split, linked int }

func replay(t *testing.T, p Policy) (tally, string) {
	t.Helper()
	g := newRig(t)
	g.restart(p)
	steps, right := week()
	var n tally
	for i := range steps {
		res := g.route(steps, i)
		home := g.itemOf(g.id(right[i]))
		switch {
		case right[i] == i && !res.Placed.Created:
			n.wrong++
		case right[i] == i:
		case res.Placed.Item.ID == home:
			n.together++
		case !res.Placed.Created && !g.continues(res.Placed.Item.ID, home):
			n.wrong++
		case g.continues(res.Placed.Item.ID, home):
			n.linked++
		default:
			n.split++
		}
	}
	return n, g.groups()
}

// continues reports whether an item is linked back to home, over any number
// of closed chat items in between.
func (g *rig) continues(id, home string) bool {
	for range 20 {
		it, err := g.svc.Get(g.t.Context(), id)
		if err != nil {
			g.t.Fatal(err)
		}
		if id = ""; len(it.Related) > 0 {
			id = it.Related[0].Item
		}
		if id == home || id == "" {
			return id == home
		}
	}
	return false
}

func TestReplayOfAWeek(t *testing.T) {
	off, groups := replay(t, Tuned)
	if again, g2 := replay(t, Tuned); again != off || g2 != groups {
		t.Fatal("the same week gave other items")
	}
	on := Tuned
	on.CloseChats = true
	closed, _ := replay(t, on)
	t.Logf("chats stay open: %+v", off)
	t.Logf("chats close:     %+v", closed)
	if off.wrong != 0 || off.split != 0 || off.linked != 0 {
		t.Errorf("open chats: %+v", off)
	}
	// Closing may cut a matter into linked pieces. It may not lose the link.
	if closed.wrong != 0 || closed.split != 0 || closed.linked == 0 {
		t.Errorf("closing chats: %+v", closed)
	}
}
