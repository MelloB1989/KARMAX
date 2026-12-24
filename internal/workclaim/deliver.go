package workclaim

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

const (
	// unconfirmed is how long a delivery may take before the orchestrator gets it.
	unconfirmed = 5 * time.Minute
	// settling is how long today's route has to show who handles an event.
	settling   = 30 * time.Second
	firstTry   = 15 * time.Second // the pause after the first failure; doubled
	longestTry = 5 * time.Minute
	// giving is how long one attempt keeps others from making it as well.
	giving = time.Minute
	// busyAgain is how soon news for an owner whose turn on the item still
	// runs is looked at again. Whatever came meanwhile goes as one.
	busyAgain = 20 * time.Second
	// busyMost is how long news waits for a turn that does not end.
	busyMost = 10 * time.Minute
	// lost is how long the orchestrator may be out of reach before the
	// operator is told.
	lost = time.Hour
	// heldAgain is how often what waits for the operator is looked at: they may
	// have given the item back.
	heldAgain = 5 * time.Minute
	keep      = 7 * 24 * time.Hour
	perTick   = 100
)

// MessageKind is what a message is about.
type MessageKind string

const (
	Event MessageKind = "event" // something happened to the item
	Stop  MessageKind = "stop"  // it is somebody else's now
	Stale MessageKind = "stale" // an owner before sent a result
	Yours MessageKind = "yours" // it was handed over
	Pause MessageKind = "pause" // it waits for the operator; the owner stays
	Late  MessageKind = "late"  // today's route answered what the owner had
)

// Message is one thing for an owner to know.
type Message struct {
	ID    string      `json:"id"` // the same one is never to be shown twice
	Kind  MessageKind `json:"kind"`
	Item  string      `json:"item"`
	Event string      `json:"event,omitempty"`
	Log   string      `json:"log,omitempty"` // the event's id in the event log
	// Say is KARMAX's own words. About and Text are not: they come from
	// messages and results, and are data to whoever reads them.
	Say    string `json:"say"`
	About  string `json:"about,omitempty"`
	Text   string `json:"text,omitempty"`
	Urgent bool   `json:"urgent,omitempty"`
	// Not had it already, by today's route.
	Not work.Actor `json:"not,omitzero"`
	// Missed is the owner who could not be reached, when it comes to the
	// orchestrator instead.
	Missed string `json:"missed,omitempty"`
	// For is who it is being given to, and Since when that began.
	For   string `json:"for,omitempty"`
	Since int64  `json:"since,omitempty"`
	// Lost: the operator was told that nobody could be reached.
	Lost bool `json:"lost,omitempty"`
	// Unsure: the event is kept on the item until the owner settles it;
	// Others are the other live items of its chat.
	Unsure bool     `json:"unsure,omitempty"`
	Others []string `json:"others,omitempty"`
	// Burst are the deliveries given together with this one.
	Burst []string `json:"burst,omitempty"`
	// Where an event came from and where an answer to it goes. From and Where
	// are what others wrote (a name, a chat's title): data, like About. Chat
	// and Thread are ids. Ask: somebody waits for an answer. Info: the reader
	// is only to know it; no answer is right.
	From   string `json:"from,omitempty"`
	Where  string `json:"where,omitempty"`
	Chat   string `json:"chat,omitempty"`
	Thread string `json:"thread,omitempty"`
	Ask    bool   `json:"ask,omitempty"`
	Info   bool   `json:"info,omitempty"`
}

// Origin is where an event came from, as others wrote it: data to the reader.
func (m Message) Origin() string {
	var out []string
	if m.Where != "" {
		out = append(out, "Came in: "+m.Where)
	}
	if m.From != "" {
		out = append(out, "From: "+m.From)
	}
	return strings.Join(out, "\n")
}

// reply is what the reader is to do about an answer, in KARMAX's words.
func (m Message) reply() string {
	switch {
	case m.Info || m.Kind == Late:
		return "For your information only: no answer is right, and do nothing about it."
	case m.Kind != Event || m.Chat == "":
		return ""
	}
	where := "chat " + m.Chat
	if m.Thread != "" {
		where += ", thread " + m.Thread
	}
	if m.Ask {
		return "An answer is expected. Answer there (" + where + "), once, through comms send; nowhere else."
	}
	return "No answer is expected. If one is right, it goes there (" + where + "), once, through comms send."
}

// Words are what the reader is told, without what others wrote.
func (m Message) Words() string {
	if r := m.reply(); r != "" {
		m.Say = strings.TrimSpace(m.Say + " " + r)
	}
	if m.Missed == "" {
		return m.Say
	}
	if m.Kind == Stop || m.Kind == Pause {
		return m.Missed + " could not be told this; see to it that it stops: " + m.Say
	}
	return "This was for " + m.Missed + ", who could not be reached: " + m.Say + " Item " + m.Item + " is still theirs. Find out what became of them, " +
		"answer or page if it cannot wait, and take the work over only if they are gone."
}

// ErrNoWay: there is no way to reach this owner, so waiting is no use.
var ErrNoWay = errors.New("workclaim: no way to reach this owner")

// ErrUnconfirmed: it is on its way, and Confirm will be called when it is there.
var ErrUnconfirmed = errors.New("workclaim: not confirmed yet")

// Hands reach the owners. Nil means there: the owner will read it. The same
// message may be given again after a crash, with the same ID.
type Hands interface {
	Give(ctx context.Context, to work.Owner, m Message) error
	// Page is for the operator, at once.
	Page(ctx context.Context, title, text string) error
}

// States of a delivery.
const (
	waits   = "waiting" // to be given at due
	onWay   = "given"   // to be confirmed by due
	prompt  = "prompt"  // for the operator's next prompt
	settled = "settled"
)

func deliveryID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "wd_" + hex.EncodeToString(sum[:12])
}

// send keeps m and makes the first attempt. An error means it is not kept.
func (d *Desk) send(ctx context.Context, m Message) error { return d.sendTo(ctx, m, work.Owner{}) }

// sendTo is send to one owner, whoever has the item; an empty one is the item's
// owner at the time.
func (d *Desk) sendTo(ctx context.Context, m Message, to work.Owner) error {
	return d.put(ctx, m, to, true)
}

// keep is send for a caller that holds d.mu: the next Tick makes the attempt.
func (d *Desk) keep(m Message) error { return d.put(context.Background(), m, work.Owner{}, false) }

func (d *Desk) put(ctx context.Context, m Message, to work.Owner, attempt bool) error {
	doc, err := json.Marshal(m)
	if err != nil {
		return err
	}
	now := d.o.Now().Unix()
	row := store.WorkDeliveryRow{ID: m.ID, ItemID: m.Item, EventID: m.Event, ToKind: string(to.Kind), State: waits, Made: now, Due: now, Doc: string(doc)}
	if len(to.Sessions) > 0 {
		row.ToSession = to.Sessions[len(to.Sessions)-1]
	}
	wait := m.Kind == Event && d.unsettled(m) && !m.Urgent
	if wait {
		row.Due += int64(settling / time.Second)
	}
	isNew := false
	if err := d.st.WorkTx(func(t *store.WorkTx) (err error) {
		isNew, err = t.PutDelivery(row)
		return err
	}); err != nil || !isNew || wait || !attempt {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.give(ctx, row); err != nil {
		d.log.Warn("work: a delivery is tried again later", zap.String("delivery", row.ID), zap.Error(err))
	}
	return nil
}

// unsettled: nobody has said yet who got this event by today's route.
func (d *Desk) unsettled(m Message) bool { return d.o.Handled != nil && m.Not.Kind == "" }

// move changes a delivery that nobody else changed meanwhile.
func (d *Desk) move(row *store.WorkDeliveryRow, state string, due time.Time, m Message) (won bool, err error) {
	return d.moveFrom(*row, row, state, due, &m)
}

// moveFrom writes m as the delivery's message. What a deletion took out of it
// since was was read stays out, also of m.
func (d *Desk) moveFrom(was store.WorkDeliveryRow, row *store.WorkDeliveryRow, state string, due time.Time, m *Message) (won bool, err error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return false, err
	}
	err = d.st.WorkTx(func(t *store.WorkTx) (err error) {
		doc := string(raw)
		now, there, err := t.Delivery(row.ID)
		if err != nil {
			return err
		}
		if there && now.Doc != was.Doc {
			if doc, err = withChanges(was.Doc, now.Doc, doc); err != nil {
				return err
			}
			var cut Message
			if err := json.Unmarshal([]byte(doc), &cut); err != nil {
				return err
			}
			*m = cut
		}
		row.State, row.Due, row.Doc = state, due.Unix(), doc
		won, err = t.MoveDelivery(was, *row)
		return err
	})
	return won, err
}

// withChanges is the JSON object doc with the fields that differ between was
// and now as they are in now. A field that doc has dropped stays dropped.
func withChanges(was, now, doc string) (string, error) {
	var before, after map[string]any
	var changed, out map[string]json.RawMessage
	for text, into := range map[*string]any{&was: &before, &now: &after, &doc: &out} {
		if err := json.Unmarshal([]byte(*text), into); err != nil {
			return "", err
		}
	}
	if err := json.Unmarshal([]byte(now), &changed); err != nil {
		return "", err
	}
	for field := range out {
		if v, ok := changed[field]; ok && !reflect.DeepEqual(before[field], after[field]) {
			out[field] = v
		}
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}

// give makes one attempt at a delivery that is due.
func (d *Desk) give(ctx context.Context, row store.WorkDeliveryRow) error {
	var m Message
	if err := json.Unmarshal([]byte(row.Doc), &m); err != nil {
		return err
	}
	now := d.o.Now()
	it, err := d.item(ctx, row.ItemID)
	if errors.Is(err, work.ErrNotFound) {
		return d.settle(ctx, &row, m)
	}
	if err != nil {
		return err
	}
	if m.Kind == Event && d.unsettled(m) {
		m.Not = d.o.Handled(m.Log)
	}
	fixed := row.ToKind != ""
	to := it.Owner
	if fixed {
		to = work.Owner{Kind: work.OwnerKind(row.ToKind)}
		if row.ToSession != "" {
			to.Sessions = []string{row.ToSession}
		}
	}
	if m.Missed == "" && m.For != named(to) {
		m.For, m.Since = named(to), now.Unix() // a new owner has 5 minutes of their own
	}
	switch {
	case !fixed && !it.Status.Live(), !fixed && handles(it.Owner, m.Not), m.Kind == Stop && sameOwner(it.Owner, to):
		// Over, or with whoever had the event anyway, or theirs again.
		return d.settle(ctx, &row, m)
	case to.Kind == "" || m.Missed != "":
		to = work.Owner{Kind: work.Orchestrator}
	case to.Kind != work.Orchestrator && now.Unix()-m.Since >= int64(unconfirmed/time.Second) && (to.Kind != work.Operator || m.Urgent):
		m.Missed = named(to)
		to = work.Owner{Kind: work.Orchestrator}
	case to.Kind == work.Operator:
		// Kept for their next prompt before they are paged, so that it is
		// there whatever becomes of the page.
		if !m.Urgent {
			_, err := d.move(&row, prompt, now.Add(heldAgain), m)
			return err
		}
	}

	one := d.o.OneActor && m.Kind == Event && m.Event != "" && !m.Info
	if one && m.Missed != "" {
		// Nobody could reach the owner: today's route acts, and names them.
		return d.unreached(ctx, &row, m, it)
	}
	if one {
		if r, err := d.Who(turnKey(m.Event, m.Log)); err != nil {
			return err
		} else if r.Who == WhoRoute {
			m.Info, m.Say = true, "Today's route had this one already ("+r.Why+")."
			one = false
		}
	}

	if m.Kind == Event && !m.Urgent && d.o.Busy != nil && now.Sub(time.Unix(row.Made, 0)) < busyMost && d.o.Busy(to, it.ID) {
		// A turn on the item still runs: no second one beside it.
		_, err := d.move(&row, waits, now.Add(busyAgain), m)
		return err
	}
	// What is given may say several things; the row keeps only its own words,
	// for a deletion finds the words of an event in the event's own row.
	say := m
	var burst []store.WorkDeliveryRow
	if m.Kind == Event && !m.Urgent {
		if burst, err = d.together(row, to, &say); err != nil {
			return err
		}
		m.Burst = say.Burst
	}
	was := row
	row.Tries++
	if won, err := d.moveFrom(was, &row, waits, now.Add(giving), &m); err != nil || !won {
		return err // or another process makes the attempt
	}
	if len(burst) == 0 {
		say = m // without what a deletion took out just now
	}
	if to.Kind == work.Operator {
		if err = d.o.Hands.Page(ctx, "Urgent, for work you have: "+it.Title, strings.TrimSpace(m.About+"\nItem "+it.ID+".")); err == nil {
			m.Urgent = false // paged; the rest is there at their next prompt
			_, err = d.move(&row, prompt, now.Add(heldAgain), m)
			return err
		}
	} else {
		if err = d.killed("give"); err != nil {
			return err
		}
		err = d.o.Hands.Give(ctx, to, say)
		if err == nil {
			if err := d.killed("given"); err != nil {
				return err
			}
		}
	}
	if errors.Is(err, ErrNoWay) && one {
		m.Missed = named(to)
		return d.unreached(ctx, &row, m, it)
	}
	if errors.Is(err, ErrNoWay) && to.Kind != work.Orchestrator {
		m.Missed = named(to)
		say.Missed = m.Missed
		to = work.Owner{Kind: work.Orchestrator}
		if err = d.killed("give"); err != nil {
			return err
		}
		err = d.o.Hands.Give(ctx, to, say)
		if err == nil {
			if err := d.killed("given"); err != nil {
				return err
			}
		}
	}
	switch {
	case err == nil:
		// The owner's taking it up is written before the delivery is over:
		// a crash in between gives it again (by its id), never loses it.
		if err := d.given(ctx, m); err != nil {
			return err
		}
		failed := []error{d.settle(ctx, &row, m)}
		for _, b := range burst {
			var bm Message
			if err := json.Unmarshal([]byte(b.Doc), &bm); err == nil {
				if err := d.given(ctx, bm); err != nil {
					failed = append(failed, err)
					continue
				}
				failed = append(failed, d.settle(ctx, &b, bm))
			}
		}
		return errors.Join(failed...)
	case errors.Is(err, ErrUnconfirmed):
		_, err = d.move(&row, onWay, now.Add(unconfirmed), m)
		return err
	}
	return errors.Join(err, d.later(ctx, &row, m, to, it))
}

// together are the other news of the item that wait for the same owner;
// they are added to m, to be given as one. Each is settled once m is given;
// until then each is tried on its own as well.
func (d *Desk) together(row store.WorkDeliveryRow, to work.Owner, m *Message) (out []store.WorkDeliveryRow, err error) {
	rows, err := d.due(waits, d.o.Now().Add(100*365*24*time.Hour), 1000)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		var o Message
		if r.ID == row.ID || r.ItemID != row.ItemID || r.ToKind != row.ToKind || r.ToSession != row.ToSession || json.Unmarshal([]byte(r.Doc), &o) != nil ||
			o.Kind != Event || o.Urgent || o.Missed != "" {
			continue
		}
		if d.unsettled(o) {
			o.Not = d.o.Handled(o.Log)
		}
		if o.Not.Kind != "" && handles(to, o.Not) {
			continue // whoever had it by today's route is the owner: it is over on its own
		}
		if len(out) == 0 {
			m.Say = "Several things came in for work you have, given together:\n- " + m.Say
		}
		m.Say += "\n- " + o.Say
		m.About = strings.TrimSpace(m.About + "\n" + o.About)
		m.Text = strings.TrimSpace(m.Text + "\n" + o.Text)
		m.Burst = append(m.Burst, r.ID)
		out = append(out, r)
	}
	return out, nil
}

// later sets the next attempt after a failed one.
func (d *Desk) later(ctx context.Context, row *store.WorkDeliveryRow, m Message, to work.Owner, it work.Item) error {
	now := d.o.Now()
	due := now.Add(min(firstTry<<min(max(row.Tries-1, 0), 10), longestTry))
	if end := time.Unix(m.Since, 0).Add(unconfirmed); to.Kind != work.Orchestrator && due.After(end) {
		due = end
	}
	if to.Kind == work.Orchestrator && !m.Lost && now.Sub(time.Unix(row.Made, 0)) >= lost {
		if err := d.o.Hands.Page(ctx, "KARMAX needs you: news about "+it.Title+" reaches nobody",
			"For an hour neither its owner nor KARMAX's own session could be given it. Item "+it.ID+". It is still tried."); err == nil {
			m.Lost = true
		}
		if m.Event != "" {
			_ = d.rec.SetDelivery(ctx, m.Event, work.DeliveryFailed)
		}
	}
	_, err := d.move(row, waits, due, m)
	return err
}

func (d *Desk) settle(ctx context.Context, row *store.WorkDeliveryRow, m Message) error {
	m.Text = "" // nobody needs it any more
	won, err := d.move(row, settled, d.o.Now(), m)
	if err != nil || !won || m.Event == "" {
		return err
	}
	if err := d.rec.SetDelivery(ctx, m.Event, work.DeliveryDelivered); err != nil && !rule(err) {
		return err
	}
	return nil
}

// Confirm says that an owner has read what was given.
func (d *Desk) Confirm(ctx context.Context, ids ...string) error {
	if !d.On() {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var failed []error
	for _, id := range ids {
		row, m, ok, err := d.stored(id)
		if err == nil && ok && row.State != settled {
			err = d.settle(ctx, &row, m)
		}
		failed = append(failed, err)
	}
	return errors.Join(failed...)
}

func (d *Desk) stored(id string) (row store.WorkDeliveryRow, m Message, ok bool, err error) {
	err = d.st.WorkRead(func(t *store.WorkTx) (err error) {
		row, ok, err = t.Delivery(id)
		return err
	})
	if err == nil && ok {
		err = json.Unmarshal([]byte(row.Doc), &m)
	}
	return row, m, ok, err
}

// ForPrompt is what waits for the operator's next prompt, oldest first. It
// stays until Confirm: a prompt that was given up showed them nothing.
func (d *Desk) ForPrompt(ctx context.Context, limit int) ([]Message, error) {
	if !d.On() {
		return nil, nil
	}
	rows, err := d.due(prompt, d.o.Now().Add(100*365*24*time.Hour), 1000)
	out := []Message{}
	for _, row := range rows {
		var m Message
		if json.Unmarshal([]byte(row.Doc), &m) != nil || len(out) == limit {
			continue
		}
		if it, err := d.item(ctx, row.ItemID); err != nil || !it.Status.Live() || row.ToKind == "" && it.Owner.Kind != work.Operator {
			continue
		}
		out = append(out, m)
	}
	return out, err
}

func (d *Desk) due(state string, by time.Time, limit int) (rows []store.WorkDeliveryRow, err error) {
	err = d.st.WorkRead(func(t *store.WorkTx) (err error) {
		rows, err = t.Deliveries(state, by.Unix(), limit)
		return err
	})
	return rows, err
}

// Tick makes the attempts that are due. Call it every minute or so.
func (d *Desk) Tick(ctx context.Context) error {
	if !d.On() {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.o.Now()
	var failed []error
	for _, state := range []string{waits, onWay, prompt} {
		rows, err := d.due(state, now, perTick)
		failed = append(failed, err)
		for _, row := range rows {
			if ctx.Err() != nil {
				return errors.Join(append(failed, ctx.Err())...)
			}
			if err := d.give(ctx, row); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", row.ID, err))
			}
		}
	}
	failed = append(failed, d.held(ctx), d.overdue(ctx), d.st.WorkTx(func(t *store.WorkTx) error {
		if _, _, err := t.Delivery(""); err != nil { // read first: see WorkTx.KVGet
			return err
		}
		return t.PurgeDeliveries(settled, now.Add(-keep).Unix())
	}))
	return errors.Join(failed...)
}

// given marks news as taken up by its owner. When today's route had it by
// then, the owner is told so at once.
func (d *Desk) given(ctx context.Context, m Message) error {
	if !d.o.OneActor || m.Kind != Event || m.Event == "" || m.Info {
		return nil
	}
	ok, r, err := d.took(m)
	if err != nil || ok {
		return err
	}
	return d.keep(Message{ID: deliveryID("late", m.Item, m.Event), Kind: Late, Item: m.Item, Event: m.Event, Log: m.Log,
		Say: "What you were just given about " + m.Item + " was answered by today's route (" + r.Why + "). Do not answer it, and do not act on it."})
}

// unreached: the owner of news cannot be reached. Today's route acts on the
// event, naming the owner, and the delivery is over.
func (d *Desk) unreached(ctx context.Context, row *store.WorkDeliveryRow, m Message, it work.Item) error {
	r, moved, err := d.routeHas(it.ID, m.Event, m.Log, m.Missed+" could not be reached", true)
	if err != nil {
		return err
	}
	var failed []error
	if moved {
		failed = append(failed, d.routeActs(ctx, r, turnKey(m.Event, m.Log)))
	}
	return errors.Join(append(failed, d.settle(ctx, row, m))...)
}
