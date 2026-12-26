package agent

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// The turn takes the word for its fallback's answer, and its send panics before
// anything goes. The session's late answer waits for the word meanwhile. The
// panic gives the word back as if the answer had been said (spoken: unsaidWhy
// nil and not mute, so ended), so the late answer is dropped, and the message
// is not answered: silence. Want: the late answer is said, or the operator is
// told; never closed as answered with nothing in the chat.
func TestReviewAPanicWhileSayingDoesNotCountAsSaid(t *testing.T) {
	h, sent := &heard{}, &heard{}
	s := &lateOnCue{cue: make(chan struct{}), gave: make(chan struct{})}
	r := laneAgent(t, "0s", func(a *Agent) {
		h.listen(a)
		a.SetCommsSend(func(_, _, text string) error {
			if text != ofSession && text != ofFallback {
				return nil
			}
			if text == ofFallback {
				close(s.cue)                       // the late answer comes now
				time.Sleep(300 * time.Millisecond) // and waits for the word
				panic("the transport broke")
			}
			sent.mu.Lock()
			sent.said = append(sent.said, text)
			sent.mu.Unlock()
			return nil
		})
	})
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		return ofFallback, nil, nil
	}}))
	e := says(operatorChat, "alpha")
	r.send(e)
	r.waitIdle()
	<-s.gave
	r.waitIdle()
	got := sent.all()
	told := h.all()
	st := r.statuses([]bus.Event{e})
	if !slices.Equal(got, []string{ofSession}) && len(told) == 0 {
		t.Errorf("nothing reached the chat (%q) and the operator was told nothing; closed as %v", got, st)
	}
	if len(got) == 0 && st[store.TurnOK] == 1 {
		t.Errorf("closed as answered with nothing said: %v", st)
	}
	_ = strings.Contains
}
