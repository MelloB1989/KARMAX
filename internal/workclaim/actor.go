package workclaim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Exactly one of two acts on an event: the item's owner, or today's route
// (whoever the event went to before there were owners). Which one is one row,
// written in one transaction of the work store and changed only by comparing
// it first, so that a crash or a second process leaves one actor: never none,
// for a promise to the owner ends at its deadline, and never two, for whoever
// moves the row second sees that it moved.

const (
	actorGroup = "workactor"
	// openGroup names the rows the sweep still has to look at (ActorRow.open),
	// so that it does not read every row of a month each minute.
	openGroup = "workactor-open"
	actorKept = 30 * 24 * time.Hour

	// WhoOwner and WhoRoute are who acts on an event.
	WhoOwner = "owner"
	WhoRoute = "route"

	// takeUp is how long the owner has to take up news that asks nothing;
	// answerWait how long a person who asked waits for the owner's answer
	// (harness: work.answer_wait; KARMAX_WORK_ANSWER_WAIT); settleWait how
	// long today's route waits for the item's owner to be known.
	takeUp     = 30 * time.Minute
	answerWait = 2 * time.Minute
	urgentWait = 2 * time.Minute
	settleWait = 6 * time.Second
	// beginWait is how long an owner has to take a question up (uptake.go;
	// KARMAX_WORK_BEGIN_WAIT).
	beginWait = time.Minute
)

// ActorRow is who acts on one event.
type ActorRow struct {
	Who   string `json:"who"`
	Owner string `json:"owner,omitempty"` // the owner as named when it was promised
	Item  string `json:"item,omitempty"`
	Log   string `json:"log,omitempty"`
	Due   int64  `json:"due,omitempty"` // a promise to the owner ends then
	Ask   bool   `json:"ask,omitempty"` // somebody waits for an answer
	Took  bool   `json:"took,omitempty"`
	Spoke string `json:"spoke,omitempty"` // who answered: WhoOwner or WhoRoute
	Why   string `json:"why,omitempty"`   // why today's route has it
	Late  bool   `json:"late,omitempty"`  // the owner was told it came too late
	// Redo: today's route has it after its first turn was silent, and is
	// still to be given it. Cleared once given, so a crash in between gives
	// it again (today's route opens one turn per event, so never twice).
	Redo bool `json:"redo,omitempty"`
	// Held: the operator holds the item. KARMAX stops acting on what does not
	// ask anything; a person who asks still gets an answer in time.
	Held bool `json:"held,omitempty"`
	// Said is the first answer's text, for the one who comes after it.
	Said string `json:"said,omitempty"`
	// Event is the work record's id of the event, by which the row follows
	// it when it moves to another item (see follow).
	Event string `json:"event,omitempty"`
	// Lapsed: found too old when one actor was switched on; nobody acts on it.
	Lapsed bool `json:"lapsed,omitempty"`
	// At is when the owner was promised it, Given when it was given (by the
	// delivery Sent), and Begun that the owner was seen working on it: the
	// begin wait runs from Given, or At before that (uptake.go).
	At    int64  `json:"at,omitempty"`
	Given int64  `json:"given,omitempty"`
	Sent  string `json:"sent,omitempty"`
	Begun bool   `json:"begun,omitempty"`
	// Turn is the turn of the speaker that answered (comms.Answering.Turn):
	// another turn of the same speaker may not answer again.
	Turn string `json:"turn,omitempty"`
	// Sending: Spoke is a promise, not yet an answer. The send was let out
	// at SpokeAt and is settled as sent (Sending cleared), failed (Spoke
	// cleared: the event is free again) or unknown (Unknown: never sent
	// blindly again; the once-only ledger, under Ledger, looks first).
	Sending bool   `json:"sending,omitempty"`
	SpokeAt int64  `json:"spoke_at,omitempty"`
	Ledger  string `json:"ledger,omitempty"`
	Unknown bool   `json:"unknown,omitempty"`
	Fails   int    `json:"fails,omitempty"`
	Told    bool   `json:"told,omitempty"`
	// Kept: the owner's late answer is on the matter's record (keepLate).
	Kept bool `json:"kept,omitempty"`
	// Chat is where the one who asked waits (comms.SameChat): only a send
	// there answers them; a word to anybody else is neither an answer nor
	// held. "" when it is not known: then any send of the event's is.
	Chat string `json:"chat,omitempty"`
	// Page: every answer failed; the operator is to be told, and the sweep
	// tries again until that goes.
	Page bool `json:"page,omitempty"`
	// Again is the count of failures at which the event's turn last opened
	// again (TakeAgain).
	Again int `json:"again,omitempty"`
}

// kept: an owner's promise that is still good at now.
func (r ActorRow) kept(now time.Time) bool {
	if r.Who != WhoOwner {
		return false
	}
	if r.Ask {
		return r.Spoke == WhoOwner || now.Unix() < r.Due
	}
	return r.Took || r.Held || now.Unix() < r.Due
}

// Verdict is what today's route is to do with an event.
type Verdict string

const (
	// Acts: today's route acts on it, as it always has.
	Acts Verdict = "act"
	// Silent: the owner acts. Today's route reads, stores and remembers the
	// event, and sends and does nothing.
	Silent Verdict = "silent"
	// Undecided: nobody has decided yet; ask again, or Claim it.
	Undecided Verdict = "undecided"
)

// Router acts on an event by today's route after its first turn was silent:
// the owner could not be reached, or did not take it up in time. Why names
// the owner and what became of the promise; it is KARMAX's own words.
type Router interface {
	RouteActs(ctx context.Context, item, event, log, why string) error
}

// turnKey is what today's route knows an event by: its line in the event log
// when it has one, else the event's own id.
func turnKey(event, log string) string { return TurnKey(event, log) }

// TurnKey is the id the record knows an event's answer by.
func TurnKey(event, log string) string {
	if log != "" {
		return log
	}
	return event
}

func actorKey(event string) string { return event }

func (d *Desk) actor(t *store.WorkTx, event string) (ActorRow, bool, error) {
	raw, found, err := t.KVGet(actorGroup, actorKey(event))
	if err != nil || !found {
		return ActorRow{}, false, err
	}
	var r ActorRow
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return ActorRow{}, false, fmt.Errorf("workclaim: the actor of %s: %w", event, err)
	}
	return r, true, nil
}

func (d *Desk) putActor(t *store.WorkTx, event string, r ActorRow) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := t.KVSet(actorGroup, actorKey(event), string(b), actorKept); err != nil {
		return err
	}
	if r.open() {
		return t.KVSet(openGroup, actorKey(event), "", actorKept)
	}
	return t.KVDelete(openGroup, actorKey(event))
}

// open: the sweep may still have to act on the row. Not open: lapsed,
// answered (and settled), today's route's own with nothing to redo, or news
// its owner took up.
func (r ActorRow) open() bool {
	switch {
	case r.Lapsed:
		return false
	case r.Sending, r.Page:
		return true
	case r.Spoke != "":
		return false
	case r.Who == WhoRoute:
		return r.Redo
	case r.Who == WhoOwner:
		return r.Ask || !r.Took && !r.Held
	}
	return false
}

// change runs f on the row of an event in one transaction; f says whether to
// write it back.
func (d *Desk) change(event string, f func(r *ActorRow, found bool) bool) (out ActorRow, found bool, err error) {
	if err := d.killed("actor"); err != nil {
		return ActorRow{}, false, err
	}
	defer func() {
		if err == nil {
			err = d.killed("actor written")
		}
	}()
	err = d.st.WorkTx(func(t *store.WorkTx) error {
		r, ok, err := d.actor(t, event)
		if err != nil {
			return err
		}
		found = ok
		if f(&r, ok) {
			if err := d.putActor(t, event, r); err != nil {
				return err
			}
			found = true
		}
		out = r
		return nil
	})
	return out, found, err
}

// Who is the row of an event, after it followed its event to the item it is
// on now; no Who when nothing is decided.
func (d *Desk) Who(event string) (ActorRow, error) {
	if !d.On() || !d.o.OneActor || event == "" {
		return ActorRow{}, nil
	}
	return d.follow(context.Background(), event)
}

// storedRow is the row of an event as it is stored.
func (d *Desk) storedRow(event string) (ActorRow, error) {
	var r ActorRow
	if !d.On() || !d.o.OneActor || event == "" {
		return r, nil
	}
	err := d.st.WorkRead(func(t *store.WorkTx) (err error) {
		r, _, err = d.actor(t, event)
		return err
	})
	return r, err
}

// urgentWait is how long an owner has for what the screen called urgent.
func (d *Desk) urgentWait() time.Duration {
	if d.o.UrgentWait > 0 {
		return d.o.UrgentWait
	}
	return urgentWait
}

func (d *Desk) limits() (take, answer time.Duration) {
	take, answer = d.o.TakeUp, d.o.AnswerWait
	if take <= 0 {
		take = takeUp
	}
	if answer <= 0 {
		answer = answerWait
	}
	return take, answer
}

// promise gives an event to its owner, unless today's route has it already;
// it returns the row as it is after.
func (d *Desk) promise(it work.Item, a Arrival) (ActorRow, error) {
	take, answer := d.limits()
	now := d.o.Now()
	r, _, err := d.change(turnKey(a.Event, a.Log), func(r *ActorRow, found bool) bool {
		if found {
			return false
		}
		due := now.Add(take)
		if a.Person {
			due = now.Add(answer)
		}
		if a.Urgent {
			due = now.Add(d.urgentWait())
		}
		*r = ActorRow{Who: WhoOwner, Owner: named(it.Owner), Item: it.ID, Log: a.Log, Due: due.Unix(), Ask: a.Person, Held: it.Owner.Kind == work.Operator, Event: a.Event, At: now.Unix(), Chat: a.Chat}
		return true
	})
	if err == nil {
		d.soon(d.deadline(r))
	}
	return r, err
}

// routeHas writes that today's route acts on an event, unless the owner's
// promise holds; it returns the row as it is after.
// With force the owner's promise ends whatever it says: the owner cannot be reached.
func (d *Desk) routeHas(item, event, log, why string, force bool) (ActorRow, bool, error) {
	now := d.o.Now()
	moved := false
	r, _, err := d.change(turnKey(event, log), func(r *ActorRow, found bool) bool {
		switch {
		case !found:
			*r = ActorRow{Who: WhoRoute, Item: item, Log: log, Why: why, Event: event}
		case r.Who == WhoOwner && r.Spoke == "" && !r.Lapsed && (force || !r.kept(now)):
			r.Who, r.Why, r.Redo = WhoRoute, why, true
		default:
			return false
		}
		moved = true
		return true
	})
	return r, moved, err
}

// Turn is asked by today's route before it acts on an event of the log.
// With claims off it is always Acts, and nothing is read or written.
func (d *Desk) Turn(ctx context.Context, event string) Verdict {
	if !d.On() || !d.o.OneActor || event == "" {
		return Acts
	}
	r, err := d.follow(ctx, event)
	if err != nil {
		d.log.Warn("work: who acts on an event could not be read; today's route acts", zap.String("event", event), zap.Error(err))
		return Acts
	}
	switch {
	case r.Lapsed:
		return Silent
	case r.Who == "":
		return Undecided
	case r.Who == WhoRoute:
		return Acts
	case r.kept(d.o.Now()):
		return Silent
	}
	return d.Claim(ctx, "", event, "", "the owner did not take it up in time")
}

// Claim makes today's route the actor of an event nobody decided on, or whose
// owner let the promise lapse. Acts when it is today's route's now.
func (d *Desk) Claim(ctx context.Context, item, event, log, why string) Verdict {
	if !d.On() || !d.o.OneActor || event == "" {
		return Acts
	}
	r, _, err := d.routeHas(item, event, log, why, false)
	if err != nil {
		d.log.Warn("work: today's route could not claim an event; it acts", zap.String("event", event), zap.Error(err))
		return Acts
	}
	if r.Who == WhoRoute {
		return Acts
	}
	return Silent
}

// Settle is how long today's route waits for an event's owner to be known
// before it claims the event.
func (d *Desk) Settle() time.Duration {
	if d.o.SettleWait > 0 {
		return d.o.SettleWait
	}
	return settleWait
}

// took marks that the owner has news in hand, once it was given: false when
// today's route had the event by then.
func (d *Desk) took(m Message) (bool, ActorRow, error) {
	if m.Event == "" {
		return true, ActorRow{}, nil
	}
	now := d.o.Now()
	r, _, err := d.change(turnKey(m.Event, m.Log), func(r *ActorRow, found bool) bool {
		switch {
		case !found:
			return false // decided before rows were kept: as it was
		case r.Who == WhoOwner && r.kept(now) && !r.Took:
			r.Took, r.Given, r.Sent = true, now.Unix(), m.ID
			return true
		}
		return false
	})
	if err != nil {
		return false, r, err
	}
	return r.Who != WhoRoute, r, nil
}

// Speak is asked at the send (comms/answer.go) by whoever answers an event:
// the first answer's text is kept, and one who may not is told who answered
// and what. An error: nobody answers until the record can be read.
func (d *Desk) Speak(ctx context.Context, event, who, text string) (ok bool, by, said string, err error) {
	if !d.On() || !d.o.OneActor || event == "" {
		return true, "", "", nil
	}
	if _, err := d.follow(ctx, event); err != nil {
		return false, "", "", err
	}
	now := d.o.Now()
	who, turn, _ := strings.Cut(who, "#") // "route#<turn>": which of its turns
	along := comms.Along(ctx)
	reserve := comms.AtDoor(ctx)
	exit, atExit := comms.ExitOf(ctx)
	if atExit {
		if stored, err := d.storedRow(event); err == nil && stored.Chat != "" && !comms.SameChat(stored.Chat, exit) {
			return true, "", "", nil // to somebody else: no answer to who asked, and never held
		}
	}
	r, _, err := d.change(event, func(r *ActorRow, found bool) bool {
		if !found {
			// Nobody was promised it: whoever speaks first is its one
			// speaker, and what becomes of the send is kept.
			ok = true
			if !reserve {
				return false
			}
			*r = ActorRow{Who: who, Log: event, Spoke: who, Turn: turn, Said: clip(text, 400), Sending: true, SpokeAt: now.Unix(), Ledger: comms.LedgerKeyOf(ctx), Chat: comms.ChatOfExit(exit)}
			return true
		}
		if r.Spoke != "" {
			// One speaker: the turn (or loop) that spoke, in as many parts as
			// it needs. A speaker that names no turn cannot be told from
			// another, so it speaks once.
			// One still being sent was let out by a process that may have died
			// with it: it is looked up first (died), never sent blindly again.
			// The same words again from the same turn are a turn run again after
			// a crash, not another part of its answer.
			ok = r.Spoke == who && r.Turn == turn && turn != "" && !r.Sending && (text == "" || clip(text, 400) != r.Said)
			return false
		}
		mine := r.Who == who || along // a burst's answer settles every event it answers
		if who == WhoRoute && r.Who == WhoOwner && !r.kept(now) {
			r.Who, r.Why, mine = WhoRoute, "the owner did not answer in time", true
		}
		if !mine {
			return false
		}
		r.Spoke, r.Turn, r.Said, ok = who, turn, clip(text, 400), true
		if r.Chat == "" && atExit {
			r.Chat = comms.ChatOfExit(exit) // the first answer says whom it answers
		}
		r.Sending, r.SpokeAt, r.Unknown, r.Told = reserve, now.Unix(), false, false
		if reserve {
			r.Ledger = comms.LedgerKeyOf(ctx)
		}
		return true
	})
	if err == nil && ok && reserve && r.Sending && r.Spoke == who && r.Turn == turn && r.SpokeAt == now.Unix() {
		comms.WhenSettled(ctx, func(ctx context.Context, o comms.Outcome) {
			if err := d.settled(ctx, event, who, turn, o); err != nil {
				d.log.Warn("work: what became of an answer could not be written; the sweep looks again", zap.String("event", event), zap.Error(err))
			}
		})
	}
	if err != nil {
		d.log.Warn("work: who may answer could not be read; nobody answers until it can", zap.String("event", event), zap.Error(err))
		return false, "", "", err
	}
	if ok {
		return true, "", "", nil
	}
	by = r.Owner
	if r.Spoke == WhoRoute || r.Spoke == "" && r.Who == WhoRoute {
		by = "today's route"
	}
	if r.Spoke == who {
		by += " in another turn"
	}
	if who == WhoOwner && r.Who == WhoRoute && !r.Kept {
		d.keepLate(event, r, text)
	}
	return false, by, r.Said, nil
}

// lateKept is how long an owner's late answer stays on its matter's record.
const lateKept = 90 * 24 * time.Hour

// keepLate puts on the matter's record what the owner worked out after today's
// route took its question over, so nobody works it out again. Once per event;
// a crash between the two writes keeps it twice, which is harmless.
func (d *Desk) keepLate(event string, r ActorRow, text string) {
	notes, ok := d.rec.(work.Notes)
	if text = strings.TrimSpace(text); !ok || text == "" || r.Item == "" {
		return
	}
	_, err := notes.AddNote(context.Background(), work.Note{Item: r.Item, Event: r.Event, By: r.Owner,
		Text: clip(r.Owner+" answered after today's route took it over ("+r.Why+"): "+text, 2000), ExpiresAt: d.o.Now().Add(lateKept).Unix()})
	if err == nil {
		_, _, err = d.change(event, func(x *ActorRow, found bool) bool {
			if !found || x.Kept {
				return false
			}
			x.Kept = true
			return true
		})
	}
	if err != nil {
		d.log.Warn("work: an owner's late answer could not be kept on its matter", zap.String("event", event), zap.Error(err))
	}
}

// overdue hands to today's route the events whose owner let the promise
// lapse, and tells the late owner.
func (d *Desk) overdue(ctx context.Context) error {
	keys, err := d.st.KVList(openGroup)
	if err != nil {
		return err
	}
	now := d.o.Now()
	var failed []error
	var next int64
	defer func() { d.next.Store(next) }()
	for _, kv := range keys {
		r, err := d.storedRow(kv.Key)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		if !r.open() {
			_ = d.st.KVDelete(openGroup, kv.Key) // written before the index knew it, or a crash between
			continue
		}
		if d.clamp(kv.Key, &r, now) != nil {
			continue
		}
		if r.Page && !r.Sending {
			failed = append(failed, d.answerAgain(ctx, kv.Key, r))
			continue
		}
		if r.Sending {
			failed = append(failed, d.died(ctx, kv.Key, r, now))
			if at := r.SpokeAt + int64(diedAfter/time.Second); next == 0 || at < next {
				next = at
			}
			continue
		}
		if r.Event != "" {
			if r, err = d.follow(ctx, kv.Key); err != nil || r.Lapsed {
				failed = append(failed, err)
				continue
			}
		}
		if r.Who == WhoRoute && r.Redo {
			failed = append(failed, d.routeActs(ctx, r, kv.Key))
			continue
		}
		if r.Who != WhoOwner {
			continue
		}
		why, force := "", false
		if r.kept(now) {
			var err error
			if why, err = d.notTaken(ctx, kv.Key, &r, now); err != nil || why == "" {
				failed = append(failed, err)
				if at := d.deadline(r); at > 0 && (next == 0 || at < next) {
					next = at
				}
				continue
			}
			force = true
		} else {
			why = r.Owner + " did not take it up in time"
			if r.Ask {
				why = r.Owner + " did not answer in time"
			}
		}
		after, moved, err := d.routeHas(r.Item, kv.Key, "", why, force)
		if err != nil || !moved {
			failed = append(failed, err)
			continue
		}
		failed = append(failed, d.routeActs(ctx, after, kv.Key))
	}
	return errors.Join(failed...)
}

// routeActs gives an event to today's route again, now that it is its own,
// and tells the owner who had it, if they had taken it up.
func (d *Desk) routeActs(ctx context.Context, r ActorRow, event string) error {
	var failed []error
	if router, ok := d.o.Hands.(Router); ok {
		failed = append(failed, router.RouteActs(ctx, r.Item, event, r.Log, r.Why))
	}
	if len(failed) == 0 || failed[0] == nil {
		_, _, err := d.change(event, func(r *ActorRow, found bool) bool {
			if !found || !r.Redo {
				return false
			}
			r.Redo = false
			return true
		})
		failed = append(failed, err)
	}
	if r.Took && r.Item != "" {
		failed = append(failed, d.keep(Message{ID: deliveryID("late", r.Item, event), Kind: Late, Item: r.Item, Event: event, Log: r.Log,
			Say: "Today's route has answered this one (" + r.Why + "). For your information: do not answer it, and do not act on it."}))
	}
	return errors.Join(failed...)
}

// meanwhile counts the events of an item the operator had while they held it.
func (d *Desk) meanwhile(item string) int {
	if !d.o.OneActor {
		return 0
	}
	rows, err := d.st.KVList(actorGroup)
	if err != nil {
		return 0
	}
	n := 0
	for _, kv := range rows {
		var r ActorRow
		if json.Unmarshal([]byte(kv.Value), &r) == nil && r.Item == item && strings.HasPrefix(r.Owner, string(work.Operator)) {
			n++
		}
	}
	return n
}

// errKilled is a test's crash: the desk stops where it is, and a new one
// carries on from what is stored.
var errKilled = errors.New("workclaim: killed")

func (d *Desk) killed(at string) error {
	if d.o.kill != nil && d.o.kill(at) {
		return errKilled
	}
	return nil
}

// chatOf writes where the one who asked waits, when the row does not say yet.
func (d *Desk) chatOf(key, chat string) error {
	if strings.TrimSpace(chat) == "" {
		return nil
	}
	_, _, err := d.change(key, func(r *ActorRow, found bool) bool {
		if !found || r.Chat != "" {
			return false
		}
		r.Chat = chat
		return true
	})
	return err
}
