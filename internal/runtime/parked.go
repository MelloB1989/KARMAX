package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// With KARMAX_PEOPLE=on, a reminder, a job or a task from before does not say
// who set it, so it cannot run as the operator's. It is parked: its row stays
// as it is and is passed over, so that turning the switch off runs it again. The
// operator gets one list of what is parked and says what goes on.

// Parked is one piece of stored work that does not say whose it is.
type Parked struct {
	Kind  string // one of the kinds below
	ID    string
	Title string // one line, for the operator
}

const (
	parkedTimer      = "timer"
	parkedJob        = "job"
	parkedTask       = "task"
	parkedDelegation = "delegation"
	parkedWait       = "wait"
	parkedDelivery   = "delivery"

	parkedGroup, parkedKey = "parked", "list"
	// parkedShown is how many one list shows. A yes covers only what was shown.
	parkedShown = 30
	parkedAgain = 72 * time.Hour
	parkedEvery = 10 * time.Minute
	parkedScan  = 100000
)

// saysNobody reports a timer's or a job's event that proves nothing of who set it.
func saysNobody(evt bus.Event) bool {
	return (evt.Kind == bus.EventTimerFired || evt.Kind == bus.EventScheduledJob) &&
		circle.OfEvent(evt, circle.Heard{Source: memory.SourceOf(evt)}).Kind == circle.Unknown
}

func timerParked(t store.Timer) bool { return saysNobody(clock.EventFor(t)) }

func jobParked(j scheduler.ScheduledJob) bool { return saysNobody(scheduler.EventFor(j)) }

func delegationParked(t store.Task) bool {
	if t.Circle != "" {
		return false
	}
	var input map[string]any
	_ = json.Unmarshal([]byte(t.Progress), &input)
	_, said := circle.Carried(input)
	return !said
}

// ParkedIn is all that the store holds and KARMAX_PEOPLE=on parks. It only reads.
func ParkedIn(s *store.Store) ([]Parked, error) {
	var out []Parked
	timers, err := s.PendingTimers("", parkedScan)
	if err != nil {
		return nil, err
	}
	for _, t := range timers {
		if timerParked(t) {
			what := payloadText(t.Payload)
			if t.Loop != "" {
				what = "the loop " + t.Loop + " goes on"
			}
			out = append(out, Parked{parkedTimer, t.ID, "reminder for " + t.FireAt.Local().Format("2 Jan 2006 15:04") + ": " + parkedLine(what)})
		}
	}
	jobs, err := s.ListJobs()
	if err != nil {
		return nil, err
	}
	for _, sj := range jobs {
		var payload map[string]any
		_ = json.Unmarshal([]byte(sj.Payload), &payload)
		if sj.Enabled && jobParked(scheduler.ScheduledJob{ID: sj.ID, Name: sj.Name, AgentID: sj.AgentID, Payload: payload}) {
			out = append(out, Parked{parkedJob, sj.ID, "repeating (" + sj.Cron + "), " + parkedLine(sj.Name+": "+payloadText(payload))})
		}
	}
	for _, status := range []string{store.TaskOpen, store.TaskWorking, store.TaskBlocked, store.TaskDelegated} {
		tasks, err := s.ListTasks(status, parkedScan)
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			if status == store.TaskDelegated {
				if delegationParked(t) {
					out = append(out, Parked{parkedDelegation, t.ID, "work in the background: " + parkedLine(t.Goal)})
				}
				continue
			}
			if t.Circle == "" {
				line := "task (" + status + "): " + parkedLine(t.Title+": "+t.Goal)
				if t.Target != "" && !goesToOperator(t.Target) {
					line += " [its result goes to another chat: " + clip(comms.Plain(t.Target), 60) + "]"
				}
				out = append(out, Parked{parkedTask, t.ID, line})
			}
		}
	}
	waits, err := s.UnclaimedWaiters()
	if err != nil {
		return nil, err
	}
	for _, w := range waits {
		out = append(out, Parked{parkedWait, w.ID, "the loop " + w.Loop + ", which waits for " + parkedLine(w.EventKind)})
	}
	held, err := parkedDeliveries(s)
	if err != nil {
		return nil, err
	}
	out = append(out, held...)
	return out, nil
}

// payloadText is what a timer or a job will say to the agent.
func payloadText(p map[string]any) string {
	if inner, ok := p["payload"].(map[string]any); ok {
		p = inner
	}
	for _, k := range []string{"prompt", "text", "message", "title"} {
		if s, _ := p[k].(string); strings.TrimSpace(s) != "" {
			return s
		}
	}
	raw, _ := json.Marshal(p)
	return string(raw)
}

func parkedLine(s string) string {
	s = strings.Join(strings.Fields(comms.Plain(safety.Mask(s))), " ")
	if short := clip(s, 200); short != s {
		return short + " (longer)"
	}
	return s
}

// parkedList is what the operator was told of what is parked.
type parkedList struct {
	Items []parkedItem `json:"items"`
	Last  int          `json:"last"` // the highest number given; none is given twice
	Text  string       `json:"text"` // as last sent
	InApp bool         `json:"in_app"`
	Sent  time.Time    `json:"sent"` // zero: Text did not go out yet
	Times int          `json:"times"`
}

type parkedItem struct {
	N int `json:"n"`
	Parked
	Left bool `json:"left"` // the operator said no: it stays parked and is not asked about
}

func (l parkedList) open() (out []parkedItem) {
	for _, it := range l.Items {
		if !it.Left {
			out = append(out, it)
		}
	}
	return out
}

func (rt *KarmaxRuntime) loadParked() (l parkedList, err error) {
	raw, found, err := rt.store.KVGet(parkedGroup, parkedKey)
	if err != nil || !found {
		return l, err
	}
	return l, json.Unmarshal([]byte(raw), &l)
}

func (rt *KarmaxRuntime) saveParked(l parkedList) error {
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return rt.store.KVSet(parkedGroup, parkedKey, string(raw), 0)
}

// holdParked makes the clock and the scheduler pass over what is parked.
func (rt *KarmaxRuntime) holdParked() {
	if !circle.Gated() {
		return
	}
	if rt.clock != nil {
		rt.clock.Hold = timerParked
	}
	if rt.scheduler != nil {
		rt.scheduler.Hold = jobParked
	}
}

// startParked tells the operator what is parked, and once more after three days.
func (rt *KarmaxRuntime) startParked(ctx context.Context) {
	if !circle.Gated() || rt.store == nil {
		return
	}
	go func() {
		t := time.NewTicker(parkedEvery)
		defer t.Stop()
		for {
			if err := rt.tellParked(time.Now()); err != nil {
				rt.log.Warn("the operator was not told yet what is parked", zap.Error(err))
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (rt *KarmaxRuntime) tellParked(now time.Time) error {
	rt.parkedMu.Lock()
	defer rt.parkedMu.Unlock()
	return rt.tellParkedLocked(now)
}

func (rt *KarmaxRuntime) tellParkedLocked(now time.Time) error {
	all, err := ParkedIn(rt.store)
	if err != nil {
		return err
	}
	l, err := rt.loadParked()
	if err != nil {
		return err
	}
	// What is gone, or goes on, is off the list.
	l.Items = slices.DeleteFunc(l.Items, func(it parkedItem) bool {
		return !slices.ContainsFunc(all, func(p Parked) bool { return p.Kind == it.Kind && p.ID == it.ID })
	})
	fresh, more := false, 0
	for _, p := range all {
		if slices.ContainsFunc(l.Items, func(it parkedItem) bool { return it.Kind == p.Kind && it.ID == p.ID }) {
			continue
		}
		if len(l.open()) >= parkedShown {
			more++
			continue
		}
		l.Last++
		l.Items, fresh = append(l.Items, parkedItem{N: l.Last, Parked: p}), true
	}
	if len(l.open()) == 0 {
		if len(l.Items) == 0 && l.Last == 0 {
			return nil
		}
		return rt.saveParked(l)
	}
	switch {
	case fresh:
		l.Text, l.InApp, l.Sent, l.Times = parkedText(l, more, false), false, time.Time{}, 0
	case l.Sent.IsZero(): // it did not go out
	case l.Times == 1 && now.Sub(l.Sent) >= parkedAgain:
		l.Text, l.InApp, l.Sent = parkedText(l, more, true), false, time.Time{}
	default:
		return nil
	}
	if !l.InApp {
		builtin.PushAppNotificationQuiet(rt.store, rt.loopDefaultAgent, "alert", "Set before KARMAX_PEOPLE was on, and waiting for your yes", l.Text)
		l.InApp = true
	}
	// Kept before it is sent: its numbers must mean the same whatever follows.
	if err := rt.saveParked(l); err != nil {
		return err
	}
	if rt.reportOperator != nil {
		if err := rt.reportOperator(l.Text); err != nil {
			return err
		}
	}
	l.Sent = now
	l.Times++
	return rt.saveParked(l)
}

func parkedText(l parkedList, more int, again bool) string {
	var b strings.Builder
	if again {
		b.WriteString("Still parked, and I will not ask again. ")
	}
	b.WriteString("These were set before KARMAX told people apart, and nothing says who set them. None is deleted, and none runs until you say so:\n")
	for _, it := range l.open() {
		fmt.Fprintf(&b, "\n%d. %s", it.N, it.Title)
	}
	if more > 0 {
		fmt.Fprintf(&b, "\n\nand %d more, which I list when these are answered.", more)
	}
	b.WriteString("\n\nAnswer \"yes\" or \"carry on\" for all of these, or \"carry on 1 3\" for some. \"no\" or \"leave 2\" leaves them parked." +
		"\nLater, or in the app, write \"carry on all\" or \"carry on 1 3\".")
	return comms.Plain(b.String())
}

// parkedAnswer is what the operator says to the list.
type parkedAnswer struct {
	yes     bool
	all     bool
	numbers []int
	// bare: words that could answer anything, so they count only right after the list.
	bare bool
}

var reParkedAnswer = regexp.MustCompile(`^(carry on|leave|yes|no)\s*[:,]?\s+(all|\d{1,6}(?:(?:\s*,\s*|\s+and\s+|\s+)\d{1,6})*)[.!]?$`)

func readParkedAnswer(text string) (a parkedAnswer, ok bool) {
	own := strings.TrimSpace(comms.Plain(text))
	low := strings.ToLower(own)
	if m := reParkedAnswer.FindStringSubmatch(low); m != nil {
		a = parkedAnswer{yes: m[1] == "yes" || m[1] == "carry on", all: m[2] == "all", bare: m[1] == "yes" || m[1] == "no"}
		for _, n := range regexp.MustCompile(`\d+`).FindAllString(m[2], -1) {
			v, _ := strconv.Atoi(n)
			a.numbers = append(a.numbers, v)
		}
		return a, true
	}
	if strings.TrimRight(low, ".! ") == "carry on" {
		return parkedAnswer{yes: true, all: true, bare: true}, true
	}
	switch answerOf(own) {
	case saysYes:
		return parkedAnswer{yes: true, all: true, bare: true}, true
	case saysNo:
		return parkedAnswer{all: true, bare: true}, true
	}
	return a, false
}

// parkedCommand carries out an answer to the list written in the app, where
// nothing says what was read last: only the words that can mean nothing else.
func (rt *KarmaxRuntime) parkedCommand(text string) (reply string, handled bool) {
	a, ok := readParkedAnswer(text)
	if !ok || a.bare || !circle.Gated() || rt.store == nil {
		return "", false
	}
	rt.parkedMu.Lock()
	defer rt.parkedMu.Unlock()
	l, err := rt.loadParked()
	if err != nil || len(l.Items) == 0 {
		return "", false
	}
	return rt.answerParked(l, a), true
}

// chatCommand answers what the operator writes in the app and no model reads.
func (rt *KarmaxRuntime) chatCommand(text string) (reply string, handled bool) {
	if reply, handled = rt.peopleCommand(text); handled {
		return reply, true
	}
	return rt.parkedCommand(text)
}

// parkedMessage is parkedCommand for a message in the operator's own chat,
// where a plain yes counts when the list is the last thing they were sent.
func (rt *KarmaxRuntime) parkedMessage(evt bus.Event) bool {
	if !circle.Gated() || rt.store == nil || !rt.ownDirectMessage(evt) {
		return false
	}
	a, ok := readParkedAnswer(saidIn(evt))
	if fwd := messageOf(evt).forwarded; !ok || fwd != nil && *fwd {
		return false
	}
	rt.parkedMu.Lock()
	defer rt.parkedMu.Unlock()
	l, err := rt.loadParked()
	if err != nil || len(l.Items) == 0 {
		return false
	}
	doubt := false
	if a.bare {
		if len(l.open()) == 0 {
			return false
		}
		var last bool
		if last, doubt = rt.answersTheList(evt, l); !last {
			return false
		}
	}
	channel, _ := evt.Payload["karmax_channel_id"].(string)
	chat, _ := evt.Payload["channel_id"].(string)
	if _, err := rt.deliverWith(store.Delivery{Key: "parked:" + evt.ID, ChannelID: channel, Target: chat}, func() error {
		reply := "I cannot tell whether that was for the list of parked work. If it was, write \"carry on all\", \"carry on 1 3\" or \"leave all\"."
		if !doubt {
			reply = rt.answerParked(l, a)
		}
		return rt.sendFrom(comms.ProducerStatus, channel, chat, reply)
	}); err != nil {
		rt.log.Warn("could not answer what the operator said to the list of parked work", zap.Error(err))
	}
	return true
}

// answersTheList reports whether the list is the last thing KARMAX sent to the
// chat of evt before its message was written. doubt is when an approval was
// shown there too, or the answer came faster than the list can be read.
func (rt *KarmaxRuntime) answersTheList(evt bus.Event, l parkedList) (last, doubt bool) {
	written := writtenAt(evt)
	if l.Sent.IsZero() || l.Sent.Truncate(time.Second).After(written) {
		return false, false
	}
	msg := messageOf(evt)
	arrived := evt.Timestamp
	if arrived.Before(written) {
		arrived = written
	}
	sent, err := rt.store.SentBetween(l.Sent.Add(-time.Minute), arrived)
	if err != nil {
		return false, false
	}
	chat := comms.ChatKey(msg.kind, msg.chat)
	for _, m := range sent {
		if comms.ChatKey(m.ChannelType, m.ChannelID) == chat {
			last = comms.Plain(m.Content) == l.Text
		}
	}
	if !last {
		return false, false
	}
	which, err := (&proposalDecideTool{store: rt.store, msg: msg}).shownSince(store.StoredProposal{}, chat, written, arrived)
	return true, err != nil || len(which) > 1 || written.Sub(l.Sent) < readingTakes
}

// answerParked does what a says and returns what to tell the operator.
func (rt *KarmaxRuntime) answerParked(l parkedList, a parkedAnswer) string {
	var picked []int // indexes in l.Items
	for i, it := range l.Items {
		if a.all && !it.Left || slices.Contains(a.numbers, it.N) {
			picked = append(picked, i)
		}
	}
	if a.all && len(picked) == 0 {
		return "Nothing on the list is open. What you left parked goes on with \"carry on\" and its number."
	}
	var unknown []string
	for _, n := range a.numbers {
		if !slices.ContainsFunc(l.Items, func(it parkedItem) bool { return it.N == n }) {
			unknown = append(unknown, strconv.Itoa(n))
		}
	}
	var done, failed []string
	for _, i := range picked {
		it := &l.Items[i]
		if a.yes {
			if err := rt.unpark(it.Parked); err != nil {
				rt.log.Error("parked work could not go on", zap.String("kind", it.Kind), zap.String("id", it.ID), zap.Error(err))
				failed = append(failed, strconv.Itoa(it.N))
				continue
			}
		}
		it.Left = !a.yes
		done = append(done, strconv.Itoa(it.N))
	}
	if err := rt.saveParked(l); err != nil {
		rt.log.Error("the list of parked work was not kept", zap.Error(err))
	}
	var parts []string
	if len(done) > 0 {
		how := "Left parked"
		if a.yes {
			how = "Going on"
		}
		parts = append(parts, how+": "+strings.Join(done, ", ")+".")
	}
	if len(failed) > 0 {
		parts = append(parts, "Not done, and still parked: "+strings.Join(failed, ", ")+".")
	}
	if len(unknown) > 0 {
		parts = append(parts, "Not on the list: "+strings.Join(unknown, ", ")+".")
	}
	if a.yes {
		rt.kickTasks()
	}
	return strings.Join(parts, " ")
}

var errParkedGone = errors.New("it is no longer there")

// unpark writes into one piece of parked work that it is the operator's.
func (rt *KarmaxRuntime) unpark(p Parked) error {
	ctx := memory.WithSource(circle.Own(context.Background(), circle.ByAnswer), memory.Source{Operator: true})
	switch p.Kind {
	case parkedTimer:
		timers, err := rt.store.PendingTimers("", parkedScan)
		if err != nil {
			return err
		}
		for _, t := range timers {
			if t.ID == p.ID {
				t.Payload = circle.Carry(ctx, t.Payload)
				return rt.store.SetTimer(t)
			}
		}
	case parkedJob:
		for _, j := range rt.scheduler.ListJobs() {
			if j.ID == p.ID {
				j.Payload = circle.Carry(ctx, j.Payload)
				return rt.scheduler.AddJob(j)
			}
		}
	case parkedWait:
		waits, err := rt.store.UnclaimedWaiters()
		if err != nil {
			return err
		}
		for _, w := range waits {
			if w.ID != p.ID {
				continue
			}
			was := w.Circle
			raw, _ := json.Marshal(waitedRun{Circle: circle.Stored(ctx), Source: memory.Internal(w.Loop)})
			w.Circle = string(raw)
			if ok, err := rt.store.SetWaiterCircle(w.ID, was, w.Circle); err != nil || !ok {
				return errors.Join(err, errParkedGone)
			}
			if was == store.WaiterHeld {
				var result map[string]any
				_ = json.Unmarshal([]byte(w.ResultJSON), &result)
				rt.resumeWaiter(rt.workCtx(), w, result)
			}
			return nil
		}
	case parkedDelivery:
		return rt.unparkDelivery(p.ID)
	case parkedTask, parkedDelegation:
		found, err := rt.store.SetTaskCircle(p.ID, circle.Stored(ctx))
		if err != nil {
			return err
		}
		if found {
			if p.Kind == parkedDelegation {
				rt.resumeDelegationsBut(func(t store.Task) bool { return t.ID != p.ID })
			}
			return nil
		}
	}
	return errParkedGone
}

// ownDirectMessage reports a message from the operator's own proven account in
// a direct chat. A chat listed as theirs is not enough, for others may write there.
func (rt *KarmaxRuntime) ownDirectMessage(evt bus.Event) bool {
	if evt.Kind != bus.EventCommsMessage || rt.people.Mode() == identity.ModeOff {
		return false
	}
	from, ok := identity.SenderFromEvent(evt)
	return ok && !from.Unverified && from.Audience == comms.AudienceDM && rt.people.IsOperator(from)
}
