package server

import (
	"context"
	"encoding/json"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// questionLate is how long a question that seems over waits for the
// transcript to say how it ended.
const questionLate = 2 * time.Second

// streamAsks is what a session asks, as one stream tells it. The transcript says
// how a question ended; one that ended without a word there is just closed.
type streamAsks struct {
	open   *fleetapi.ChatQuestion // as the client has it
	now    *fleetapi.ChatQuestion // as last read
	over   string                 // the last that ended
	since  time.Time              // when open seemed over
	asking bool
	stale  bool // more was written, or said, since now was read
	next   time.Time
	read   chan askedNow
}

type askedNow struct {
	q   *fleetapi.ChatQuestion
	err error
}

// ended is a question's end that the transcript has.
func (a *streamAsks) ended(id string) {
	a.over, a.stale = id, true
	if a.open != nil && a.open.ID == id {
		a.open = nil
	}
}

// look has the question be read anew when it may be another. It never waits:
// the read may be a sudo, and the stream's rights are looked at meanwhile.
func (a *streamAsks) look(ctx context.Context, d ChatDesk, s fleetapi.DeskSession) {
	if asking := chatStatus(s) == fleetapi.ChatAsking; asking != a.asking {
		a.asking, a.stale = asking, true
	}
	select {
	case got := <-a.read:
		a.read = nil
		switch {
		case got.err != nil:
			chatLog("chat: stream: %v", got.err)
			a.stale, a.next = true, time.Now().Add(time.Second)
		case !a.stale: // else it may be from before
			a.now = got.q
		}
	default:
	}
	if !a.asking {
		a.now = nil
		return
	}
	if !a.stale || a.read != nil || time.Now().Before(a.next) {
		return
	}
	a.stale, a.read = false, make(chan askedNow, 1)
	go func(to chan<- askedNow) {
		var q *fleetapi.ChatQuestion
		err := panics.Caught("chat: question of "+s.Name, chatLog, func() (err error) {
			q, err = chatQuestion(ctx, d, s)
			return err
		})
		to <- askedNow{q, err}
	}(a.read)
}

// tell sends what changed. gone says the session asks nothing any more, whatever its transcript says.
func (a *streamAsks) tell(e *events, gone bool) error {
	if a.open != nil && (gone || a.now == nil || a.now.ID != a.open.ID) {
		if a.since.IsZero() {
			a.since = time.Now()
		}
		if !gone && time.Since(a.since) < questionLate {
			return nil
		}
		a.over, a.open = a.open.ID, nil
		if err := e.send(fleetapi.EventQuestion, "", fleetapi.ChatQuestionOver{ID: a.over, Closed: true}); err != nil {
			return err
		}
	}
	a.since = time.Time{}
	if gone || a.open != nil || a.now == nil || a.now.ID == a.over {
		return nil
	}
	a.open = a.now
	return e.send(fleetapi.EventQuestion, "", a.open)
}

// questionOver is the end of question id, by the line that has its result: a cancelled one's has no answers.
func questionOver(line []byte, id string) *fleetapi.ChatQuestionOver {
	var l struct {
		Result json.RawMessage `json:"toolUseResult"`
	}
	var r struct {
		Answers map[string]string `json:"answers"`
	}
	_ = json.Unmarshal(line, &l)
	_ = json.Unmarshal(l.Result, &r)
	return &fleetapi.ChatQuestionOver{ID: id, Answered: r.Answers != nil, Closed: r.Answers == nil}
}
