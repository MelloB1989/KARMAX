package agent

import (
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// slowAdd holds the disk write of one event until let go, as a loaded disk
// does: accept has taken it then, and not yet put it in its lane.
type slowAdd struct {
	laneStore
	id      string
	writing chan struct{}
	letGo   chan struct{}
	once    sync.Once
}

func (s *slowAdd) AddLaneEvent(e store.LaneEvent) (string, error) {
	if e.EventID == s.id {
		s.once.Do(func() { close(s.writing) })
		<-s.letGo
	}
	return s.laneStore.AddLaneEvent(e)
}

// A message of the burst that is announced and being accepted, its write to
// the disk slow, is still on its way: the turn of the messages before it
// waits for it rather than starting without it.
func TestAMessageBeingAcceptedIsWaitedForByItsBurst(t *testing.T) {
	p := reviewPlacer()
	third := says(operatorChat, "the third part")
	slow := &slowAdd{id: third.ID, writing: make(chan struct{}), letGo: make(chan struct{})}
	r := laneAgent(t, "2s", func(a *Agent) {
		a.SetItemResolver(p.place)
		slow.laneStore = a.store
		a.laneDeps.store = slow
	})
	p.clock = r.clock
	starts := r.startClock()
	decided := r.a.Coming(third)
	r.send(says(operatorChat, "the first part"), says(operatorChat, "the second part"))
	sent := make(chan struct{})
	go func() { r.send(third); decided(); close(sent) }()
	<-slow.writing
	for range 100 { // 5 s: past the quiet time, short of MaxWait
		time.Sleep(3 * time.Millisecond)
		r.clock.advance(50 * time.Millisecond)
	}
	if got := starts(); len(got) != 0 {
		t.Errorf("a turn started without the part still being accepted")
	}
	close(slow.letGo)
	<-sent
	r.settle()
	turns := r.session.turns()
	if len(turns) != 1 {
		t.Fatalf("%d turns, want 1", len(turns))
	}
	answeredOnce(t, turns, "the first part", "the second part", "the third part")
}
