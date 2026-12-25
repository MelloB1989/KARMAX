package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

// The shadow says what the lanes do with the same events: TestReplaying…
// counts 24 turns at 0s and 22 at 5s with the lanes themselves.
func TestTheShadowDecidesAsTheLanesDo(t *testing.T) {
	r := laneAgent(t, "", nil)
	at := r.clock.Now()
	for setting, want := range map[string]int{"1ns": 24, "5s": 22} {
		t.Setenv("KARMAX_COALESCE_SHADOW", setting)
		cfg, err := LaneShadowFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		var notes []*shadowNote
		var free time.Time
		for i, e := range replayShape() {
			n := &shadowNote{evt: shaped(e, i), arrived: at.Add(e.at), taken: at.Add(e.at), began: at.Add(e.at), turn: true}
			// As it really goes: each turn waits for the session, and takes replayTurn.
			if free = laterOf(free, n.began).Add(replayTurn); true {
				n.ended = free
			}
			notes = append(notes, n)
		}
		rows := shadowLanes(r.a, *cfg, notes)
		turns, seen := map[string]int{}, map[string]bool{}
		for _, row := range rows {
			turns[row.Turn]++
			seen[row.EventID] = true
			if row.Ran != replayTurn {
				t.Fatalf("a turn of %v counts as %v", replayTurn, row.Ran)
			}
			if row.WouldStart.Before(row.Arrived) {
				t.Fatalf("it would start before it arrived: %+v", row)
			}
		}
		if len(turns) != want || len(seen) != len(notes) {
			t.Errorf("at %s: %d turns over %d of %d events, want %d turns", setting, len(turns), len(seen), len(notes), want)
		}
		for _, row := range rows {
			if row.Size != turns[row.Turn] {
				t.Fatalf("%+v is in a turn of %d", row, turns[row.Turn])
			}
		}
	}
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// With the shadow on, everything is as without it: the same turns and answers,
// the same journal, and nothing in the lanes' own tables.
func TestTheShadowChangesNothing(t *testing.T) {
	type seen struct{ turns, answers, journal string }
	run := func(shadow string) (seen, *laneRig) {
		t.Setenv("KARMAX_COALESCE_SHADOW", shadow)
		screened := 0
		r := laneAgent(t, "", func(a *Agent) {
			a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) {
				screened++
				return e, !strings.Contains(fmt.Sprint(e.Payload), "junk")
			})
		})
		r.failOn("too hard")
		var evs []bus.Event
		for i, text := range []string{"one", "junk", "two", "too hard", "three"} {
			e := posted("room", text)
			e.ID = fmt.Sprintf("same-%d", i)
			evs = append(evs, e)
		}
		chat := says(operatorChat, "and from the chat")
		chat.ID = "same-chat"
		evs = append(evs, chat)
		var j []string
		for _, e := range evs { // one after another, so the order is the same each time
			r.send(e)
			eventually(t, "it is over", func() bool {
				row, _, _ := r.st.AgentTurnByEvent(e.ID)
				return row.Status != store.TurnRunning
			})
			row, _, _ := r.st.AgentTurnByEvent(e.ID)
			j = append(j, fmt.Sprint(row.EventID, row.Status, row.Attempt, row.Error))
		}
		if screened != len(evs) {
			t.Errorf("shadow %q: %d screenings of %d events", shadow, screened, len(evs))
		}
		if r.a.laneSet() != nil {
			t.Fatalf("shadow %q made lanes", shadow)
		}
		time.Sleep(20 * time.Millisecond)
		r.clock.advance(time.Hour)
		if s := r.a.laneShadow(); s != nil {
			s.wg.Wait()
		}
		open, batches, err := r.st.OpenLanes("a")
		if err != nil || len(open)+len(batches) != 0 {
			t.Errorf("shadow %q left %d events and %d turns in lanes, %v", shadow, len(open), len(batches), err)
		}
		if state, err := r.st.AddLaneEvent(store.LaneEvent{EventID: "same-0", AgentID: "a"}); err != nil || state != store.LaneAdded {
			t.Errorf("shadow %q stored an event in lanes: %s %v", shadow, state, err)
		}
		if _, held, err := r.st.LaneLeaseOf("a"); held || err != nil {
			t.Errorf("shadow %q took the lanes' lease", shadow)
		}
		return seen{fmt.Sprint(len(r.session.turns())), strings.Join(r.chats.all(), "\n"), strings.Join(j, "\n")}, r
	}
	off, _ := run("")
	on, r := run("1ns")
	if on != off {
		t.Errorf("with the shadow:\n%+v\nwithout:\n%+v", on, off)
	}
	rows, err := r.st.LaneShadows("a", time.Time{}.AddDate(1970, 0, 0))
	if err != nil || len(rows) != 5 { // all but the junk
		t.Fatalf("%d events in the shadow, %v", len(rows), err)
	}
}

// Events that were each a turn of their own, though they came while the session
// was busy, are what lanes would have joined. That is written down.
func TestTheShadowWritesDownWhatWouldHaveJoined(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_SHADOW", "1ns")
	r := laneAgent(t, "", nil)
	release := r.busyWith()
	var evs []bus.Event
	for i := range 4 {
		r.clock.advance(time.Second)
		evs = append(evs, posted("room", fmt.Sprint("line ", i)))
		r.send(evs[i])
	}
	r.clock.advance(time.Minute)
	release()
	eventually(t, "all are over", func() bool { return r.statuses(evs)[store.TurnOK] == 4 })
	time.Sleep(20 * time.Millisecond)
	if n := len(r.session.turns()); n != 5 {
		t.Fatalf("%d turns really ran, want one each", n)
	}
	r.clock.advance(time.Minute)
	r.a.laneShadow().wg.Wait()
	rows, err := r.st.LaneShadows("a", r.clock.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	sizes := map[int]int{}
	for i, row := range rows {
		// The session was let go after all had come, and that is when lanes
		// would have gone on.
		if i > 0 && row.WouldStart.Sub(rows[4].Arrived) < time.Minute-time.Second {
			t.Errorf("%s would have started at %v, while the session was taken", row.EventID, row.WouldStart)
		}
		sizes[row.Size]++
	}
	if len(rows) != 5 || sizes[1] != 1 || sizes[4] != 4 {
		t.Fatalf("%d rows, sizes %v", len(rows), sizes)
	}
}

// A setting that cannot be read is none, and never lanes; and with lanes on
// there is no shadow of them.
func TestWhenThereIsNoShadow(t *testing.T) {
	for _, c := range []struct {
		shadow, coalesce string
		lanes            bool
	}{{"", "", false}, {"soon", "", false}, {"-1s", "", false}, {"0", "", false}, {"1ns", "1ns", true}} {
		t.Setenv("KARMAX_COALESCE_SHADOW", c.shadow)
		r := laneAgent(t, c.coalesce, nil)
		if r.a.laneShadow() != nil || (r.a.laneSet() != nil) != c.lanes {
			t.Errorf("%+v: shadow %v, lanes %v", c, r.a.laneShadow() != nil, r.a.laneSet() != nil)
		}
	}
}

// An event that never ends, its mailbox having been dropped with it, does not
// keep the rest from being written down, and is forgotten in time.
func TestAnEventThatNeverEndsDoesNotSilenceTheShadow(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_SHADOW", "1ns")
	r := laneAgent(t, "", nil)
	s := r.a.laneShadow()
	s.arrived(posted("room", "lost"))
	went := func(text string) {
		e := posted("room", text)
		s.arrived(e)
		s.taken(e)
		s.judged(e, true)
		s.over(e)
	}
	written := func(n int) {
		t.Helper()
		eventually(t, fmt.Sprint(n, " written down"), func() bool {
			r.clock.advance(time.Minute)
			rows, err := r.st.LaneShadows("a", time.Time{}.AddDate(1970, 0, 0))
			return err == nil && len(rows) == n
		})
	}
	went("one")
	written(1)
	r.clock.advance(shadowStep)
	went("two")
	written(2)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.notes) != 0 {
		t.Fatalf("%d notes are kept", len(s.notes))
	}
}

// A turn that held the session and the one that waited for it may end in the
// same instant. Whichever order the notes come in, the one that waited would
// have started once the first was over.
func TestTheShadowKnowsWhoHadTheSessionWhenTheyEndTogether(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_SHADOW", "1ns")
	cfg, err := LaneShadowFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	r := laneAgent(t, "", nil)
	at := r.clock.Now()
	end := at.Add(time.Minute)
	holder := &shadowNote{evt: posted("elsewhere", "occupying"), arrived: at, taken: at, began: at, ended: end, turn: true}
	waiter := &shadowNote{evt: posted("room", "line"), arrived: at.Add(time.Second), taken: at.Add(time.Second), began: at.Add(time.Second), ended: end, turn: true}
	for _, notes := range [][]*shadowNote{{holder, waiter}, {waiter, holder}} {
		for _, row := range shadowLanes(r.a, *cfg, notes) {
			if row.EventID == waiter.evt.ID && row.WouldStart.Before(end) {
				t.Errorf("with the notes in order %s, %s: the waiter would have started at %v, before the holder ended at %v",
					notes[0].evt.ID, notes[1].evt.ID, row.WouldStart, end)
			}
		}
	}
}
