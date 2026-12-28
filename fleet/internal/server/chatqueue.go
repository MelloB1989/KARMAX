package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// ChatQueue has what people write to a session on fleetd's host wait in the
// ledger until its Claude Code takes it: in one order for everybody, one
// after the other, each once, over a restart of fleetd too. A session has one
// worker while anything waits for it, and only the first message is tried.
//
// A message is waiting, then going from right before its paste, then sent. What
// fails before the paste leaves it waiting. After it, the input box and the
// transcript say what became of it; when they do not, it is unsure and is
// never typed in again by itself.
type ChatQueue struct {
	DB  *ledger.DB
	Log func(format string, args ...any)

	d     ChatDesk
	files *chatFiles
	// ask is a request of who, with the rights they have now: Tailnet's.
	ask func(ctx context.Context, who tailnet.Who, way, path string) (*http.Request, error)
	// here says who is at an address of the tailnet now: Tailnet's too.
	here WhoIs

	mu      sync.Mutex
	ctx     context.Context            // nil until Run
	typing  map[string]chan struct{}   // by answerKey: an answer that is being typed, closed once it is noted whose
	lacks   map[string]lack            // by a message's id and what it lacks
	asking  map[string]context.Context // by a message's id: the request that it waits with
	outs    map[string]outLook         // by a message's id: whether it could be taken out
	stood   map[string]string          // by a message's id: what stands in the box of one that was left there
	holds   map[string]ledger.Queued   // by session: the message that was left standing in its input box, while others wait for that
	work    map[string]chan struct{}
	ended   map[string]time.Time // since when a session with messages waiting has no Claude Code
	changed chan struct{}
	all     sync.WaitGroup
}

// The queue's times.
var (
	queueLook   = time.Second            // how often a session that takes nothing is looked at
	queueQuick  = 2 * time.Second        // how long a client that knows the queue is held for a message that goes at once
	queueHeld   = 30 * time.Second       // and one that does not, until its message is taken out
	queueKeeps  = 6 * time.Hour          // how long a message waits at most
	queueFiles  = 10 * time.Minute       // and for a file of it that cannot be fetched, with all the others behind it
	queueAway   = time.Minute            // and for its writer's device, once the tailnet does not know it any more
	queueStands = 3 * time.Minute        // and stands in the box, not sent, before those behind it are told whose it is
	queueBoxed  = 10 * time.Minute       // and waits for somebody's words in the box to go, before the operators are told
	queueOuts   = 3 * time.Second        // how old may be what is told of whether a message can be taken out
	queueUnread = time.Minute            // and one that cannot be read now, as for another OS user after a call that did not end
	queueProof  = 10 * time.Second       // how long a transcript has to show a message after fleetd was stopped
	queueTells  = 24 * time.Hour         // how long a message that did not go is shown to its writer after they first saw it
	queueLate   = 5 * time.Second        // how far a transcript's clock may be off
	queueGrace  = 2 * time.Minute        // how long a session may have ended before what waits for it is told so: one restored after a boot ends for a moment
	queueSettle = 100 * time.Millisecond // between two looks for a request's end
)

// queueRows is how many messages are remembered, for the ids of a transcript's.
const queueRows = 50_000

// WithChatQueue is ops whose chat API lets messages wait in q. Run starts it.
func WithChatQueue(ops Ops, q *ChatQueue) Ops { return withChatQueue{layer: layer{ops}, q: q} }

type withChatQueue struct {
	layer
	q *ChatQueue
}

func queueOf(ops Ops) *ChatQueue {
	w, _ := layerOf[withChatQueue](ops)
	return w.q
}

// WithQueue has q ask for its writers' rights as they are when a message goes in.
func WithQueue(q *ChatQueue) TailnetOption {
	return func(c *tailnetCustom) { c.queue = q }
}

func (q *ChatQueue) logf(format string, args ...any) {
	if q.Log != nil {
		q.Log("chat queue: "+format, args...)
	}
}

// Run goes on with what waited when fleetd stopped, and works until ctx ends.
// The API and Tailnet must have been made with q before.
func (q *ChatQueue) Run(ctx context.Context) {
	if q.d == nil || q.ask == nil {
		return
	}
	if n, err := q.DB.QueueLeft(time.Now()); err != nil {
		q.logf("%v", err)
	} else if n > 0 {
		q.logf("%d messages of clients that were waiting for an answer when fleetd stopped were taken out", n)
	}
	q.mu.Lock()
	q.ctx = ctx
	q.mu.Unlock()
	ss, err := q.DB.QueueSessions()
	if err != nil {
		q.logf("%v", err)
	}
	for _, s := range ss {
		q.wake(s)
	}
	q.all.Go(func() {
		had, gone := map[string]bool{}, map[string]time.Time{}
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(queueProof / 2):
			}
			if err := q.lose(ctx, had, gone); err != nil && ctx.Err() == nil {
				q.logf("%v", err)
			}
		}
	})
	for {
		if err := errors.Join(q.DB.DropQueued(time.Now().Add(-queueTells), queueRows), q.DB.DropAnswers(time.Now().Add(-answerKept))); err != nil {
			q.logf("%v", err)
		}
		q.forgetGone(ctx)
		select {
		case <-ctx.Done():
			q.all.Wait()
			return
		case <-time.After(time.Hour):
		}
	}
}

// moves is closed at the next change of any session's queue.
func (q *ChatQueue) moves() <-chan struct{} {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.changed == nil {
		q.changed = make(chan struct{})
	}
	return q.changed
}

func (q *ChatQueue) moved() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.changed != nil {
		close(q.changed)
		q.changed = nil
	}
}

// wake has session's worker look now, and starts it when there is none.
func (q *ChatQueue) wake(session string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ctx == nil || q.ctx.Err() != nil {
		return
	}
	if c := q.work[session]; c != nil {
		select {
		case c <- struct{}{}:
		default:
		}
		return
	}
	if q.work == nil {
		q.work = map[string]chan struct{}{}
	}
	c, ctx := make(chan struct{}, 1), q.ctx
	q.work[session] = c
	q.all.Add(1)
	go func() {
		defer q.all.Done()
		q.run(ctx, session, c)
	}()
}

// run gives session its messages until none waits.
func (q *ChatQueue) run(ctx context.Context, session string, woken <-chan struct{}) {
	for {
		again := false
		err := panics.Caught("chat queue: "+session, q.logf, func() (err error) {
			again, err = q.next(ctx, session)
			return err
		})
		if err != nil && ctx.Err() == nil {
			q.logf("session %s: %v", session, err)
		}
		if again && err == nil {
			continue
		}
		q.mu.Lock()
		if left, err := q.DB.QueueOpen(session); ctx.Err() != nil || err == nil && len(left) == 0 { // under mu: what is put in now finds no worker, and starts one
			delete(q.work, session)
			delete(q.ended, session)
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-woken:
		case <-time.After(queueLook):
		}
	}
}

// next looks at session and tries its first message; again when that one is over and the next can be tried.
func (q *ChatQueue) next(ctx context.Context, session string) (again bool, err error) {
	s, there, err := q.session(ctx, session)
	if err != nil {
		return false, err
	}
	now := time.Now()
	of := ""
	if there && !q.isOver(s, now) {
		of = deskAt(s).Of
	}
	over, err := q.DB.QueueEnd(session, of, ledger.QueueRefused, fleetapi.WhyOver, now)
	if err != nil {
		return false, err
	}
	late, err := q.DB.QueueExpire(session, now.Add(-queueKeeps), now)
	if err != nil {
		return false, err
	}
	if over+late > 0 {
		q.moved()
	}
	all, err := q.DB.QueueOpen(session)
	if err != nil || len(all) == 0 {
		return false, err
	}
	x := all[0]
	switch {
	case x.State == ledger.QueueGoing: // a try that did not end, or the one before a restart
		return q.settle(ctx, s, x.Of == of, x)
	default:
		return q.give(ctx, s, x)
	}
}

func (q *ChatQueue) session(ctx context.Context, name string) (s fleetapi.DeskSession, there bool, err error) {
	l, err := q.d.Changes(ctx, "", 0)
	if err != nil {
		return s, false, err
	}
	i := slices.IndexFunc(l.Sessions, func(s fleetapi.DeskSession) bool { return s.Name == name })
	if i < 0 {
		return s, false, nil
	}
	return l.Sessions[i], true, nil
}

// isOver says that s has had no Claude Code for a while.
func (q *ChatQueue) isOver(s fleetapi.DeskSession, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if chatStatus(s) != fleetapi.ChatEnded {
		delete(q.ended, s.Name)
		return false
	}
	since, ok := q.ended[s.Name]
	if !ok {
		if q.ended == nil {
			q.ended = map[string]time.Time{}
		}
		q.ended[s.Name], since = now, now
	}
	return now.Sub(since) >= queueGrace
}

// memory is told whose message goes into a session; it may be nil.
func (q *ChatQueue) memory() *DeskMemory { return deskMemoryOf(q.files.ops) }

// end has x be over, or waiting again, and says so.
func (q *ChatQueue) end(x ledger.Queued, state, why string) (bool, error) {
	is, err := q.DB.QueueMove(x.ID, state, why, time.Now(), ledger.QueueWaiting, ledger.QueueGoing)
	if is {
		q.moved()
		if state == ledger.QueueSent {
			chatLog("chat: %q sent a message to session %s", x.Login, x.Session)
		} else if state != ledger.QueueWaiting {
			q.logf("a message of %q to session %s did not go: %s %s", x.Login, x.Session, state, why)
		}
	}
	return err == nil && state != ledger.QueueWaiting, err
}

// waits has x wait on, and say why.
func (q *ChatQueue) waits(x ledger.Queued, why string) (bool, error) {
	is, err := q.DB.QueueWhy(x.ID, why, time.Now())
	if is {
		q.moved()
	}
	return false, err
}

// deskLooker is what the desk says of a session without typing; a desk that cannot is just tried.
type deskLooker interface {
	Taking(ctx context.Context, name string) (why string, err error)
	Typed(ctx context.Context, name, text string) (desk.Typed, error)
	// Enter sends a text that stands in the input box, and never pastes it.
	Enter(ctx context.Context, name, text string, may func() error) error
	// TakeOut empties the input box of a text that stands there, all of it and alone.
	TakeOut(ctx context.Context, name, text string, may func() error) error
	// CanTakeOut is the error that TakeOut would have now.
	CanTakeOut(ctx context.Context, name, text string) error
}

// asks notes the request of a message that waits only for as long as its
// client does: without an id nothing knows the client's next try as the same
// message. forget takes the note away.
func (q *ChatQueue) asks(id string, request context.Context) (forget func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.asking == nil {
		q.asking = map[string]context.Context{}
	}
	q.asking[id] = request
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		delete(q.asking, id)
	}
}

// hungUp says that the request of message id is over, and the message with it.
func (q *ChatQueue) hungUp(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	request := q.asking[id]
	return request != nil && request.Err() != nil
}

// errQueueOut is a message that was taken out before its paste.
var errQueueOut = errors.New("taken back")

// held notes whose message, that was left standing there, keeps session's input box from what waits, for as long as it does.
func (q *ChatQueue) held(ctx context.Context, look deskLooker, session, why string) {
	var holder ledger.Queued
	if why == fleetapi.WhyBox {
		all, err := q.DB.QueueStuck(session, time.Now().Add(-queueTells))
		if err != nil {
			q.logf("%v", err)
		}
		if len(all) > 0 {
			x := all[0]
			if text, known := q.stoodAs(x); known {
				if typed, err := look.Typed(ctx, session, text); err == nil && typed == desk.TypedStands {
					holder = x
				}
			}
		}
	}
	q.mu.Lock()
	was := q.holds[session].ID
	if q.holds == nil {
		q.holds = map[string]ledger.Queued{}
	}
	if q.holds[session] = holder; holder.ID == "" {
		delete(q.holds, session)
	}
	q.mu.Unlock()
	if was != holder.ID {
		q.moved()
	}
}

// stands notes text as what stands of x in the input box.
func (q *ChatQueue) stands(x ledger.Queued, text string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stood == nil || len(q.stood) > 1000 {
		q.stood = map[string]string{}
	}
	q.stood[x.ID] = text
}

// stoodAs is what was typed in of x; not known when fleetd began anew since, and x has files, whose places were in it.
func (q *ChatQueue) stoodAs(x ledger.Queued) (text string, known bool) {
	q.mu.Lock()
	text, known = q.stood[x.ID]
	q.mu.Unlock()
	if !known {
		text = x.By.Sign(x.Text)
	}
	return text, queueSum(text) == x.Sum
}

// inBox says that x was left standing in the input box, as far as is known.
func inBox(x ledger.Queued) bool {
	return x.Why == fleetapi.WhyStands && (x.State == ledger.QueueGoing || x.State == ledger.QueueUnsure)
}

// outLook is why a message could not be taken out at a time, "" when it could.
type outLook struct {
	why string
	at  time.Time
}

// noOut says why x, which stands in the input box of s, cannot be taken out
// now, "" when it can: looked at every queueOuts, however many ask.
func (q *ChatQueue) noOut(s fleetapi.DeskSession, x ledger.Queued) string {
	text, known := q.stoodAs(x)
	look, ok := q.d.(deskLooker)
	if !ok || !known {
		return fleetapi.NoOutWords
	}
	q.mu.Lock()
	was, is := q.outs[x.ID]
	q.mu.Unlock()
	if is && time.Since(was.at) < queueOuts {
		return was.why
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	now := outLook{at: time.Now()}
	switch err := look.CanTakeOut(ctx, s.Name, text); {
	case err == nil:
	case errors.Is(err, desk.ErrWatched):
		now.why = fleetapi.NoOutTerminal
	case errors.Is(err, desk.ErrPartShown):
		now.why = fleetapi.NoOutPart
	default:
		now.why = fleetapi.NoOutScreen
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.outs == nil || len(q.outs) > 1000 {
		q.outs = map[string]outLook{}
	}
	q.outs[x.ID] = now
	return now.why
}

// out takes message id, which stands in the input box of s, out of it, for its
// writer or an admin who may write there.
func (q *ChatQueue) out(r *http.Request, c chatRights, s fleetapi.DeskSession, id string) (any, error) {
	x, err := q.DB.QueuedByID(id)
	mine := strings.EqualFold(x.Login, c.login)
	switch {
	case errors.Is(err, ledger.ErrNoQueued) || err == nil && (x.Session != s.Name || x.Of != deskAt(s).Of || !mine && !c.admin):
		return nil, notFound{fmt.Errorf("no message %q of yours stands in the input box of this session", clip(id))}
	case err != nil:
		return nil, err
	case !inBox(x):
		return nil, conflict{errors.New("the message does not stand in the input box")}
	}
	look, ok := q.d.(deskLooker)
	text, known := q.stoodAs(x)
	if !ok || !known {
		return nil, conflict{errors.New("fleetd was started anew and does not know its exact words any more: take it out at the terminal")}
	}
	err = look.TakeOut(r.Context(), s.Name, text, func() error {
		c, err := chatNow(r)
		if err == nil {
			err = c.may(custom.ChatSend, s)
		}
		if err == nil && !mine && !c.admin {
			err = forbidden{errors.New("only its writer or an admin takes a message out")}
		}
		return err
	})
	ctx := context.WithoutCancel(r.Context()) // it is out by now: that is noted also when the client hung up
	if err != nil {
		q.mu.Lock()
		delete(q.outs, x.ID) // the next look at the queue says why
		q.mu.Unlock()
		q.moved()
		if typed, e := look.Typed(ctx, s.Name, text); e == nil && typed != desk.TypedStands && x.State == ledger.QueueUnsure {
			if is, _ := q.DB.QueueMove(x.ID, x.State, "", x.Ended, x.State); is { // nobody is offered it again
				q.moved()
			}
		}
		return nil, err
	}
	if found, _, err := q.inTranscript(ctx, s, x); err == nil && found { // an Enter from before was only taken now
		return nil, conflict{errors.New("the message was sent just before: it is in the chat")}
	}
	q.memory().unwritten(s.Name, x.ID)
	state, why := ledger.QueueBack, ""
	if !mine {
		state, why = ledger.QueueRefused, fleetapi.WhyOut
	}
	if _, err := q.DB.QueueOut(x.ID, state, why, time.Now()); err != nil {
		return nil, err
	}
	q.logf("%q took a message of %q out of the input box of session %s", c.login, x.Login, s.Name)
	q.moved()
	q.wake(s.Name)
	return map[string]bool{"ok": true}, nil
}

// give types x into s, when s takes it now.
func (q *ChatQueue) give(ctx context.Context, s fleetapi.DeskSession, x ledger.Queued) (again bool, err error) {
	if look, ok := q.d.(deskLooker); ok {
		why, err := look.Taking(ctx, s.Name)
		q.held(ctx, look, s.Name, why)
		switch {
		case errors.Is(err, desk.ErrNoSession):
			return q.end(x, ledger.QueueRefused, fleetapi.WhyOver)
		case err != nil:
			_, _ = q.waits(x, fleetapi.WhyFleet)
			return false, err
		case why != "":
			return q.waits(x, why)
		}
	}
	r, c, err := q.writer(ctx, s, x)
	if err != nil {
		return q.unlet(x, err)
	}
	at := deskAt(s)
	with, err := q.files.take(r, at, x.Files)
	if err != nil {
		return q.unlet(x, err)
	}
	leave, err := q.files.turns.enter(ctx, s.Name) // a new session's first message is given without the queue
	if err != nil {
		return false, err
	}
	defer leave()
	text, err := q.files.lay(r, at, x.Text, with)
	if err != nil {
		return q.unlet(x, err)
	}
	q.has(x, fleetapi.WhyFiles)
	return q.say(ctx, r, s, x, c.who.Sign(text), with)
}

// lack is since when something was missing at every look, and the last of them.
type lack struct{ since, last time.Time }

// lacking is for how long x lacks something by now, that why says; has says
// that it does not any more. Two looks count as one time when no more than
// apart is between them: what was in between nobody saw.
func (q *ChatQueue) lacking(x ledger.Queued, why string, apart time.Duration) time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.lacks == nil {
		q.lacks = map[string]lack{}
	}
	now := time.Now()
	l := q.lacks[x.ID+why]
	if now.Sub(l.last) > apart {
		l.since = now
	}
	l.last = now
	q.lacks[x.ID+why] = l
	return now.Sub(l.since)
}

func (q *ChatQueue) has(x ledger.Queued, why string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.lacks, x.ID+why)
}

// errDeviceGone is a writer whose device the tailnet does not know any more.
var errDeviceGone = errors.New("the device it was written on is not in the tailnet any more")

// deviceThere says that the tailnet still knows the device that x was written
// on, as the same person's: what fleetd asks of every request as it comes in.
// One that is only switched off is known.
func (q *ChatQueue) deviceThere(ctx context.Context, x ledger.Queued) error {
	wh, err := q.here.WhoIs(ctx, x.Addr)
	switch {
	case err != nil && !errors.Is(err, tailnet.ErrNotPeer):
		return unreadable{err}
	case err == nil && wh.StableID == x.Who.StableID && strings.EqualFold(wh.Login, x.Who.Login):
		q.has(x, fleetapi.WhyDevice)
		return nil
	case q.lacking(x, fleetapi.WhyDevice, queueAway/2) < queueAway:
		return unreadable{errDeviceGone}
	}
	return errDeviceGone
}

// writer is a request of x's writer as they are now, when they may still write to s.
func (q *ChatQueue) writer(ctx context.Context, s fleetapi.DeskSession, x ledger.Queued) (*http.Request, chatRights, error) {
	if err := q.deviceThere(ctx, x); err != nil {
		return nil, chatRights{}, err
	}
	r, err := q.ask(ctx, x.Who, x.Way, fleetapi.PathChat+"/"+s.Name+fleetapi.PathChatMessages)
	if err != nil {
		return nil, chatRights{}, err
	}
	r.SetPathValue("id", s.Name)
	c, err := chatNow(r)
	if err == nil {
		err = c.may(custom.ChatSend, s)
	}
	return r, c, err
}

// unlet has x wait when what it needs cannot be read now, and ends it when it is refused.
func (q *ChatQueue) unlet(x ledger.Queued, err error) (bool, error) {
	var no forbidden
	var none notFound
	var other conflict
	switch {
	case isUnreadable(err):
		return q.waits(x, fleetapi.WhyRights)
	case errors.Is(err, errDeviceGone):
		return q.end(x, ledger.QueueRefused, fleetapi.WhyDevice)
	case errors.As(err, &no), errors.As(err, &none) && !errors.Is(err, ledger.ErrNoFile) && len(x.Files) == 0:
		return q.end(x, ledger.QueueRefused, fleetapi.WhyRights)
	case errors.As(err, &none), errors.Is(err, ledger.ErrNoFile), len(x.Files) > 0 && errors.As(err, &other):
		return q.end(x, ledger.QueueRefused, fleetapi.WhyFiles)
	}
	if len(x.Files) == 0 {
		_, _ = q.waits(x, fleetapi.WhyFleet)
		return false, err
	}
	// A store that does not answer may do so soon. All the others wait behind this one, so not for long.
	if q.lacking(x, fleetapi.WhyFiles, queueFiles/2) >= queueFiles {
		q.logf("%s: %v", x.ID, err)
		return q.end(x, ledger.QueueRefused, fleetapi.WhyFiles)
	}
	_, _ = q.waits(x, fleetapi.WhyFiles)
	return false, err
}

// lets says right before x is typed in, or sent, that its writer still may, and that x is going now.
func (q *ChatQueue) lets(ctx context.Context, r *http.Request, s fleetapi.DeskSession, x ledger.Queued) error {
	if err := q.deviceThere(ctx, x); err != nil {
		return err
	}
	c, err := chatNow(r)
	if err == nil {
		err = c.may(custom.ChatSend, s)
	}
	return err
}

// enter presses Enter on text, x as it is signed, which stands in s's input
// box. It is never pasted again: when it stands there no more, somebody at the
// terminal sent it or took it out, and the next look finds it in the transcript or does not.
func (q *ChatQueue) enter(ctx context.Context, r *http.Request, look deskLooker, s fleetapi.DeskSession, x ledger.Queued, text string, with []ledger.File) (bool, error) {
	var refused error
	err := q.files.going(deskAt(s), with, func() error {
		return look.Enter(ctx, s.Name, text, func() error {
			if refused = q.lets(ctx, r, s, x); refused != nil {
				return refused
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			q.memory().writesOf(r.Context(), s.Name, text, x.ID)
			return nil
		})
	})
	switch {
	case err == nil:
		return q.end(x, ledger.QueueSent, "")
	case refused != nil && !isUnreadable(refused):
		return q.end(x, ledger.QueueUnsure, fleetapi.WhyRights)
	case refused != nil:
		return q.waits(x, fleetapi.WhyRights)
	case ctx.Err() != nil:
		return false, nil
	}
	if typed, e := look.Typed(ctx, s.Name, text); e == nil && typed == desk.TypedStands {
		q.stands(x, text)
		if q.lacking(x, fleetapi.WhyStands, queueStands/2) >= queueStands {
			return q.end(x, ledger.QueueUnsure, fleetapi.WhyStands)
		}
		_, _ = q.waits(x, fleetapi.WhyStands)
	}
	if errors.Is(err, desk.ErrNotTaking) || errors.Is(err, desk.ErrUnsure) { // the next look says more
		err = nil
	}
	return false, err
}

// say types text, x as it is signed, into s. Right before the paste x is going, unless it was taken back or its writer lost the right.
func (q *ChatQueue) say(ctx context.Context, r *http.Request, s fleetapi.DeskSession, x ledger.Queued, text string, with []ledger.File) (bool, error) {
	var refused error
	went := false
	err := q.files.going(deskAt(s), with, func() error {
		return q.d.Say(ctx, s.Name, text, func() error {
			if refused = q.lets(ctx, r, s, x); refused != nil {
				return refused
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if q.hungUp(x.ID) { // nothing is typed for a request that is over: its writer may have sent the words again
				if _, err := q.DB.QueueGiveUp(x.ID, x.Why, time.Now()); err != nil {
					return err
				}
				return errQueueOut
			}
			switch is, err := q.DB.QueueGo(x.ID, queueSum(text), time.Now()); {
			case err != nil:
				return err
			case !is:
				return errQueueOut
			}
			went = true
			q.memory().writesOf(r.Context(), s.Name, text, x.ID) // what memory has on it is looked up once the session reads it, for who may read there then
			q.moved()
			return nil
		})
	})
	switch {
	case err == nil:
		return q.end(x, ledger.QueueSent, "")
	case errors.Is(err, errQueueOut):
		return true, nil
	case refused != nil:
		return q.unlet(x, refused)
	case ctx.Err() != nil && !went:
		return false, nil
	case !went && errors.Is(err, desk.ErrNoSession):
		return q.end(x, ledger.QueueRefused, fleetapi.WhyOver)
	case !went && errors.Is(err, desk.ErrNotTaking):
		return q.waits(x, fleetapi.WhyScreen)
	case !went:
		_, _ = q.waits(x, fleetapi.WhyFleet)
		return false, err
	}
	// It may have been pasted. What is not known now, the next look settles.
	typed := desk.TypedNot
	if look, ok := q.d.(deskLooker); ok {
		var e error
		if typed, e = look.Typed(context.WithoutCancel(ctx), s.Name, text); e != nil {
			typed = desk.TypedGone
		}
	}
	if errors.Is(err, desk.ErrUnsure) && typed == desk.TypedNot { // Enter was pressed, and the pane has another's mark by now: never back into the line
		typed = desk.TypedGone
	}
	if errors.Is(err, desk.ErrNotTaking) {
		err = nil
	}
	switch typed {
	case desk.TypedNot:
		q.memory().unwritten(s.Name, x.ID)
		_, e := q.end(x, ledger.QueueWaiting, fleetapi.WhyScreen)
		return false, errors.Join(err, e)
	case desk.TypedStands:
		q.stands(x, text)
		_, e := q.waits(x, fleetapi.WhyStands)
		return false, errors.Join(err, e)
	}
	return false, err
}

// settle finds out what became of x, whose paste had begun.
func (q *ChatQueue) settle(ctx context.Context, s fleetapi.DeskSession, there bool, x ledger.Queued) (bool, error) {
	if x.Msg != "" { // somebody read it in the transcript
		return q.end(x, ledger.QueueSent, "")
	}
	if !there {
		return q.end(x, ledger.QueueUnsure, fleetapi.WhyOver)
	}
	found, unread, err := q.inTranscript(ctx, s, x)
	if err != nil {
		return false, err
	}
	if found {
		return q.end(x, ledger.QueueSent, "")
	}
	r, c, err := q.writer(ctx, s, x)
	if err != nil && !isUnreadable(err) {
		return q.end(x, ledger.QueueUnsure, fleetapi.WhyRights) // it may stand in the box: nobody presses Enter for them
	}
	if err != nil {
		return q.waits(x, fleetapi.WhyRights)
	}
	long, proof := time.Since(x.Went), queueProof
	if unread {
		proof = queueUnread
	}
	text := ""
	with, err := q.files.take(r, deskAt(s), x.Files)
	if err == nil {
		text, err = q.files.lay(r, deskAt(s), x.Text, with)
	}
	if err != nil {
		if long > proof {
			return q.end(x, ledger.QueueUnsure, fleetapi.WhyFiles)
		}
		return false, err
	}
	text = c.who.Sign(text)
	if look, ok := q.d.(deskLooker); ok && queueSum(text) == x.Sum { // else the writer has another name now, and it is not this text that stands there
		typed, err := look.Typed(ctx, s.Name, text)
		stands := err == nil && typed == desk.TypedStands
		switch {
		case err != nil && long < queueKeeps: // it cannot be seen now
			return false, nil
		case stands && long < queueKeeps:
			return q.enter(ctx, r, look, s, x, text, with)
		case stands:
			return q.end(x, ledger.QueueUnsure, fleetapi.WhyStands)
		}
	}
	if long < proof {
		return false, nil
	}
	return q.end(x, ledger.QueueUnsure, "")
}

// queueSum is a sum of a message as a transcript is searched for it: neither its spaces nor what is no letter counts.
func queueSum(text string) string {
	sum := sha256.Sum256([]byte(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, norm.NFC.String(desk.Unpasted(strings.ToValidUTF8(text, ""))))))
	return hex.EncodeToString(sum[:])
}

// inTranscript says that s's transcript has x since it went, in Claude Code's
// own queue too. The same words sent twice prove nothing.
func (q *ChatQueue) inTranscript(ctx context.Context, s fleetapi.DeskSession, x ledger.Queued) (found, unread bool, err error) {
	if twin, err := q.DB.QueueTwin(x, x.Went.Add(-queueKeeps)); err != nil || twin || s.Claude == "" {
		return false, false, err
	}
	fate, err := q.fate(ctx, s, x)
	return fate == desk.FateWaits || fate == desk.FateRead, err != nil, nil
}

// fate is what s's transcript says became of x since it went.
func (q *ChatQueue) fate(ctx context.Context, s fleetapi.DeskSession, x ledger.Queued) (desk.Fate, error) {
	return desk.FateOf(func(to int64, limit int) ([]byte, int64, error) {
		return q.d.TranscriptBefore(ctx, s.User, s.Claude, to, limit)
	}, func(t string) bool { return queueSum(t) == x.Sum }, x.Went)
}

// deskQueues is a desk that sees Claude Code's own queue on its screen.
type deskQueues interface {
	Queues(ctx context.Context, name string) (bool, error)
}

// lose looks at the messages that Claude Code had, and that no transcript is
// known to have: one that was taken out of Claude Code's own queue again, or
// that is nowhere while Claude Code does nothing, is unsure from then on. had
// are those that are known to be read, and gone since when others are nowhere.
func (q *ChatQueue) lose(ctx context.Context, had map[string]bool, gone map[string]time.Time) error {
	now := time.Now()
	all, err := q.DB.QueueHad(now.Add(-queueKeeps), now.Add(-queueProof))
	if err != nil {
		return err
	}
	of := func(id string) bool {
		return slices.ContainsFunc(all, func(x ledger.Queued) bool { return x.ID == id })
	}
	maps.DeleteFunc(had, func(id string, _ bool) bool { return !of(id) })
	maps.DeleteFunc(gone, func(id string, _ time.Time) bool { return !of(id) })
	for _, x := range all {
		if had[x.ID] {
			continue
		}
		s, there, err := q.session(ctx, x.Session)
		if err != nil || !there || s.Unseen || s.Claude == "" || deskAt(s).Of != x.Of {
			continue
		}
		fate, err := q.fate(ctx, s, x)
		if err != nil {
			delete(gone, x.ID)
			continue
		}
		status := chatStatus(s)
		rests := status == fleetapi.ChatEnded
		if status == fleetapi.ChatIdle {
			rests = true
			if look, ok := q.d.(deskQueues); ok {
				waits, err := look.Queues(ctx, s.Name)
				rests = err == nil && !waits
			}
		}
		switch {
		case fate == desk.FateRead:
			had[x.ID] = true
			continue
		case fate == desk.FateTaken:
		case fate == desk.FateNone && rests, status == fleetapi.ChatEnded:
		default:
			delete(gone, x.ID)
			continue
		}
		if gone[x.ID].IsZero() {
			gone[x.ID] = now
		}
		if now.Sub(gone[x.ID]) < queueProof {
			continue
		}
		is, err := q.DB.QueueMove(x.ID, ledger.QueueUnsure, "", now, ledger.QueueSent)
		if err != nil {
			return err
		}
		if is {
			q.logf("a message of %q to session %s was sent, and its Claude Code does not have it any more", x.Login, x.Session)
			q.moved()
		}
	}
	return nil
}

// post puts a message in and answers it: that it is in, or that it waits.
func (q *ChatQueue) post(r *http.Request, c chatRights, s fleetapi.DeskSession, in fleetapi.ChatSend) (any, error) {
	if chatStatus(s) == fleetapi.ChatEnded {
		return nil, fmt.Errorf("%w: no Claude Code runs in it", desk.ErrNotTaking)
	}
	at := deskAt(s)
	if _, err := q.files.take(r, at, in.Files); err != nil { // they are bound to the chat when the message goes
		return nil, err
	}
	wh, ok := r.Context().Value(whoKey{}).(tailnet.Who)
	if !ok {
		return nil, forbidden{errOwnHost}
	}
	asked, err := json.Marshal([]any{in.Text, in.Files})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(asked)
	id := "w-" + chatID()
	if in.ID == "" && !in.Queue { // before the line can come to it
		defer q.asks(id, r.Context())()
	}
	x, err := q.DB.Enqueue(ledger.Queued{ID: id, Session: s.Name, Of: at.Of, Login: c.login, Client: in.ID, Who: wh, Way: wayOf(r), By: c.who,
		Asked: hex.EncodeToString(sum[:]), Text: in.Text, Files: in.Files, Stays: in.Queue, At: time.Now(), Addr: r.RemoteAddr}, fleetapi.ChatQueueMine, fleetapi.ChatQueueAll)
	switch {
	case errors.Is(err, ledger.ErrQueueOther):
		return nil, conflict{err}
	case errors.Is(err, ledger.ErrQueueAway):
		return nil, namedConflict{err, fleetapi.CodeTakenBack}
	case errors.Is(err, ledger.ErrQueueMine):
		return nil, tooMany{fmt.Errorf("%d of your messages wait for this session, the most there may be: take one back, or wait", fleetapi.ChatQueueMine)}
	case errors.Is(err, ledger.ErrQueueFull):
		return nil, tooMany{fmt.Errorf("%d messages wait for this session, the most there may be", fleetapi.ChatQueueAll)}
	case err != nil:
		return nil, err
	}
	q.moved()
	q.wake(s.Name)
	return q.answer(r, x, in.Queue)
}

// answer waits for what becomes of x, as long as its client is held for it.
func (q *ChatQueue) answer(r *http.Request, x ledger.Queued, stays bool) (any, error) {
	held := queueHeld
	if stays {
		held = queueQuick
	}
	gone := r.Context().Done()
	for end := time.Now().Add(held); ; {
		moves := q.moves()
		now, err := q.DB.QueuedByID(x.ID)
		if err != nil {
			return nil, err
		}
		out := fleetapi.ChatSent{OK: true, Message: x.ID}
		switch now.State {
		case ledger.QueueSent:
			return out, nil
		case ledger.QueueWaiting, ledger.QueueGoing:
		default:
			return nil, queueNo(now)
		}
		if gone == nil && x.Client == "" && now.State == ledger.QueueGoing { // its writer is told by a notification what becomes of it
			if is, err := q.DB.QueueHung(x.ID); err != nil || is {
				return nil, cmp.Or(err, because(r.Context(), context.Cause(r.Context())))
			}
		}
		left := time.Until(end)
		if left <= 0 && stays {
			out.Queued, out.Why = true, now.Why
			if out.Place = q.place(now); out.Place > 1 {
				out.Why = fleetapi.WhyBehind
			}
			return out, nil
		}
		if left <= 0 {
			place := q.place(now)
			if now.Stays { // asked again meanwhile, by a client that was told that it waits
				out.Queued, out.Why, out.Place = true, now.Why, place
				return out, nil
			}
			back, err := q.DB.QueueGiveUp(x.ID, now.Why, time.Now())
			if err != nil {
				return nil, err
			}
			if back {
				q.moved()
				q.wake(x.Session)
				why := now.Why
				if place > 1 {
					why = fleetapi.WhyBehind
				}
				return nil, queueNo(ledger.Queued{State: ledger.QueueBack, Why: why})
			}
			if left < -queueHeld { // it stands in the box, and may still go: nothing more is known now
				return nil, queueNo(ledger.Queued{State: ledger.QueueUnsure, Why: now.Why})
			}
			left = queueSettle
		}
		t := time.NewTimer(min(left, time.Second))
		select {
		case <-moves:
		case <-t.C:
		case <-gone:
			gone = nil
			if stays {
				return nil, because(r.Context(), context.Cause(r.Context()))
			}
			// Without an id nothing knows the next try of a client that hung up as the same message.
			if x.Client == "" || errors.Is(context.Cause(r.Context()), errDraining) {
				end = time.Now()
			}
		}
		t.Stop()
	}
}

func (q *ChatQueue) place(x ledger.Queued) int {
	all, err := q.DB.QueueOpen(x.Session)
	if err != nil {
		return 0
	}
	return 1 + slices.IndexFunc(all, func(y ledger.Queued) bool { return y.ID == x.ID })
}

// queueNo is why a message did not go, as its request is told.
func queueNo(x ledger.Queued) error {
	why := map[string]string{
		fleetapi.WhyBehind:   "others were before it",
		fleetapi.WhyBox:      "somebody's words stand in the input box at the terminal",
		fleetapi.WhyAsks:     "it asks something, to be answered first",
		fleetapi.WhyStarting: "it is still starting",
		fleetapi.WhyScreen:   "its input box is not on its screen",
		fleetapi.WhyStands:   "it stands in the input box at the terminal",
		fleetapi.WhyRights:   "you may not write to this session any more",
		fleetapi.WhyDevice:   errDeviceGone.Error(),
		fleetapi.WhyOver:     "the session is over",
		fleetapi.WhyFiles:    "a file of it cannot be had",
		fleetapi.WhyOut:      "an admin took it out of the input box",
		"restart":            "fleetd was restarted",
	}[x.Why]
	switch {
	case x.Away:
		return namedConflict{ledger.ErrQueueAway, fleetapi.CodeTakenBack}
	case x.State == ledger.QueueRefused && x.Why == fleetapi.WhyRights:
		return forbidden{errors.New(why)}
	case x.State == ledger.QueueUnsure:
		return conflict{fmt.Errorf("nobody can tell whether this message arrived: look at the session before you write it again")}
	case x.State == ledger.QueueExpired:
		return conflict{errors.New("the message waited too long, and was not sent")}
	}
	return conflict{fmt.Errorf("%w, and the message was not sent: %s", desk.ErrNotTaking, cmp.Or(why, "it could not go in in time"))}
}

// forget forgets the words of a session that was ended.
func (q *ChatQueue) forget(session string) {
	if q == nil {
		return
	}
	if err := q.DB.QueueForget(session); err != nil {
		q.logf("the words of session %s, which is gone: %v", session, err)
	}
}

// forgetGone forgets those of sessions that ended by themselves, or while fleetd did not run.
func (q *ChatQueue) forgetGone(ctx context.Context) {
	kept, err := q.DB.QueueKept()
	if err != nil {
		q.logf("%v", err)
		return
	}
	if q.d == nil { // no desk on this host
		return
	}
	for _, name := range kept {
		if _, there, err := q.session(ctx, name); err == nil && !there {
			q.forget(name)
		}
	}
}

// back takes message id of the caller's back, or puts away one that did not go.
func (q *ChatQueue) back(c chatRights, session, id string) (any, error) {
	x, err := q.DB.QueuedByID(id)
	if errors.Is(err, ledger.ErrNoQueued) || err == nil && (x.Session != session || !strings.EqualFold(x.Login, c.login)) {
		return nil, notFound{fmt.Errorf("no message %q of yours waits for this session", clip(id))} // of another's not a word
	}
	if err != nil {
		return nil, err
	}
	is, err := q.DB.QueueTakeBack(id, time.Now())
	if err == nil && !is {
		is, err = q.DB.QueueAway(id, c.login)
	}
	if err != nil {
		return nil, err
	}
	if !is {
		return nil, conflict{errors.New("the message is on its way in, or in: it cannot be taken back")}
	}
	q.moved()
	q.wake(session)
	return map[string]bool{"ok": true}, nil
}

// shown is s's queue as c sees it.
func (q *ChatQueue) shown(s fleetapi.DeskSession, c chatRights) ([]fleetapi.QueuedMessage, error) {
	if q == nil {
		return nil, nil
	}
	now := time.Now()
	all, err := q.DB.QueueShown(s.Name, deskAt(s).Of, c.login, now.Add(-queueKeeps), now.Add(-queueTells))
	q.saw(all)
	writes := c.may(custom.ChatSend, s) == nil
	if err == nil && writes && c.admin { // what another left in the box is theirs to look after
		var stuck []ledger.Queued
		if stuck, err = q.DB.QueueStuck(s.Name, now.Add(-queueTells)); len(stuck) > 0 && stuck[0].Of == deskAt(s).Of && !strings.EqualFold(stuck[0].Login, c.login) {
			all = append(stuck[:1:1], all...)
		}
	}
	out := q.view(all, c.login)
	for i, x := range all {
		if writes && inBox(x) && (out[i].Mine || c.admin) {
			out[i].NoOut = q.noOut(s, x)
			out[i].Out = out[i].NoOut == ""
		}
	}
	return out, err
}

// saw notes that login is shown now which of their messages did not go.
func (q *ChatQueue) saw(all []ledger.Queued) {
	for _, x := range all {
		if x.Over() && x.State != ledger.QueueSent && x.Seen.IsZero() {
			if err := q.DB.QueueSeen(x.ID, time.Now()); err != nil {
				q.logf("%v", err)
			}
		}
	}
}

// undone are login's messages that went nowhere, of any session.
func (q *ChatQueue) undone(login string) ([]fleetapi.QueuedMessage, error) {
	if q == nil {
		return nil, nil
	}
	all, err := q.DB.QueueUndone(login, time.Now().Add(-queueTells))
	q.saw(all)
	return q.view(all, login), err
}

func (q *ChatQueue) view(all []ledger.Queued, login string) (out []fleetapi.QueuedMessage) {
	place := 0
	var holds *ledger.Queued // whose message stands in the box, so that the others wait
	for _, x := range all {
		if !x.Over() {
			q.mu.Lock()
			if h, ok := q.holds[x.Session]; ok {
				holds = &h
			}
			q.mu.Unlock()
			if x.State == ledger.QueueGoing && x.Why == fleetapi.WhyStands {
				holds = &x
			}
			break
		}
	}
	for _, x := range all {
		m := fleetapi.QueuedMessage{ID: x.ID, Session: x.Session, Text: x.Text, Time: x.At, By: chatBy(&x.By), State: x.State, Why: x.Why, Mine: strings.EqualFold(x.Login, login)}
		if m.Mine {
			m.Client = x.Client
		}
		if !x.Over() {
			if place++; place > 1 {
				m.Why = fleetapi.WhyBehind
			}
			if holds != nil && holds.ID != x.ID {
				m.Why, m.Holds = fleetapi.WhyBox, chatBy(&holds.By)
			}
			m.Place = place
		}
		for _, id := range x.Files {
			name := "a file"
			if q.files.m != nil {
				if f, err := q.files.m.DB.File(id); err == nil {
					name = f.Name
				}
			}
			m.Files = append(m.Files, name)
		}
		out = append(out, m)
	}
	return out
}

// named is the queue's id of a message that a transcript has, and its writer; "" when it did not come through it.
func (q *ChatQueue) named(session, msg, text string, at time.Time) (id string, by *who.Person) {
	id, err := q.DB.QueueClaim(session, msg, queueSum(text), at.Add(queueLate))
	if err == nil && id != "" {
		var x ledger.Queued
		if x, err = q.DB.QueuedByID(id); err == nil {
			return id, &x.By
		}
	}
	if err != nil {
		q.logf("%v", err)
	}
	return "", nil
}

type queueKey struct{}

// queueIn is the queue that the chat API's handlers put into their requests.
func queueIn(ctx context.Context) *ChatQueue {
	q, _ := ctx.Value(queueKey{}).(*ChatQueue)
	return q
}

// streamQueue is what a stream told of the queue.
type streamQueue struct{ last []byte }

func (t *streamQueue) tell(e *events, q *ChatQueue, s fleetapi.DeskSession, c chatRights) error {
	if q == nil {
		return nil
	}
	ms, err := q.shown(s, c)
	if err != nil {
		q.logf("%v", err)
		return nil
	}
	if ms == nil {
		ms = []fleetapi.QueuedMessage{}
	}
	b, err := json.Marshal(ms)
	if err != nil || bytes.Equal(b, t.last) || t.last == nil && len(ms) == 0 {
		return err
	}
	t.last = b
	return e.send(fleetapi.EventQueue, "", fleetapi.ChatQueue{Messages: ms})
}

// over tells the end of a session that is gone: the caller's own messages that did not go in, and nothing of others'.
func (t *streamQueue) over(e *events, q *ChatQueue, s fleetapi.DeskSession, c chatRights) {
	if q == nil {
		return
	}
	if _, there, err := q.session(context.Background(), s.Name); err != nil || there {
		return
	}
	if n, err := q.DB.QueueEnd(s.Name, "", ledger.QueueRefused, fleetapi.WhyOver, time.Now()); err != nil {
		q.logf("%v", err)
	} else if n > 0 {
		q.moved()
	}
	ms, err := q.shown(s, c)
	ms = slices.DeleteFunc(ms, func(m fleetapi.QueuedMessage) bool { return !m.Mine })
	if err != nil || len(ms) == 0 {
		return
	}
	_ = e.send(fleetapi.EventQueue, "", fleetapi.ChatQueue{Messages: ms})
	_ = e.flush()
}

// chatQueueRoute takes a message back, or out of the input box.
func chatQueueRoute(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), d ChatDesk, q *ChatQueue) {
	route("POST "+fleetapi.PathChat+"/{id}"+fleetapi.PathChatMessages+"/{message}"+fleetapi.PathChatOut, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		c, err := chatNow(r)
		if err != nil {
			return nil, err
		}
		if q == nil || strings.HasPrefix(r.PathValue("id"), agentChatID) {
			return nil, notFound{errors.New("no messages stand in an input box here")}
		}
		s, err := chatFind(r, d, c, custom.ChatSend)
		if err != nil {
			return nil, err
		}
		v, err := q.out(r, c, s, r.PathValue("message"))
		return v, chatErr(r, err)
	}, tailscale)
	route("DELETE "+fleetapi.PathChat+"/{id}"+fleetapi.PathChatMessages+"/{message}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		c, err := chatNow(r)
		if err != nil {
			return nil, err
		}
		if q == nil || strings.HasPrefix(r.PathValue("id"), agentChatID) {
			return nil, notFound{errors.New("no messages wait here that could be taken back")}
		}
		v, err := q.back(c, r.PathValue("id"), r.PathValue("message"))
		return v, chatErr(r, err)
	}, tailscale)
}

// again is a request of who's as Tailnet would let it in now, without one: for a message that waited.
func (o *tailnetCustom) again(devices Devices, guestOpen int) func(context.Context, tailnet.Who, string, string) (*http.Request, error) {
	return func(ctx context.Context, wh tailnet.Who, way, path string) (*http.Request, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, path, http.NoBody)
		if err != nil {
			return nil, err
		}
		if way == who.CLI {
			r.Header.Set("User-Agent", "Go-http-client/1.1") // as wayOf reads it
		}
		notice := func() {
			for _, g := range o.groups {
				g.now()
			}
		}
		read := func() (*Caller, error) {
			d, err := devices.ResolveDevice(wh, time.Now())
			if err != nil {
				return nil, unreadable{fmt.Errorf("fleetd cannot read its access list: %v", err)}
			}
			grants := grantsOf(o.groups, wh)
			if d.Role == "" && len(grants) > 0 {
				d.Role = fleetapi.RoleGroup
			}
			if d.Role == "" {
				return nil, forbidden{errors.New("this device's access to the fleet was taken away")}
			}
			c := &Caller{Login: wh.Login, Name: wh.Name, Role: string(d.Role), MaxOpen: guestOpen, Device: wh.Node, StableID: wh.StableID, Shared: wh.Shared,
				Groups: grants, Named: true, Person: whoOf(r, o.groups, wh, d, grants)}
			if d.Role == fleetapi.RoleGuest {
				c.Lent = d.Agents
			}
			return c, nil
		}
		next := devices.RightsChanged() // before the tag is read
		notice()
		c, err := read()
		if err != nil {
			return nil, err
		}
		st := newStanding(c, next, devices.RightsChanged, read)
		st.notice = notice
		ctx = context.WithValue(ctx, whoKey{}, wh)
		ctx = context.WithValue(ctx, standingKey{}, st)
		return r.WithContext(ctx), nil
	}
}
