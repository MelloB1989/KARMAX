package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

const (
	remindUrgent = time.Hour       // between the reminders of what is urgent
	remindMost   = 4               // in a day, of one request; from then on once each morning
	remindLater  = 5 * time.Minute // when it cannot be said now who may read it
	remindSpread = 2 * time.Hour   // over which people are first told of what is older than the reminders
	remindLines  = 10              // of one message
)

// What is decided on GitHub is answered there. This one choice says here that it was: it ends the request, and whoever
// asked is told to look there.
const (
	answeredThere = "answered_there"
	answeredLabel = "Already answered on GitHub"
)

// saysAnswered says that r has that choice. An extension's has not: the extension sees by itself what became of it.
func saysAnswered(r ledger.Request) bool {
	_, _, isExt := extKey(r.KeyOf())
	return r.Authority == fleetapi.AuthorityGitHub && waits(r.Kind) && !isExt
}

// holdsWork says that something stands still until a request is answered: a review only when it names what.
func holdsWork(r ledger.Request) bool {
	return r.Kind != fleetapi.RequestReview && waits(r.Kind) || r.Kind == fleetapi.RequestReview && len(r.Holds) > 0
}

// quiet says that a request only stands in the list and rings nobody: it is an agent's question that no session is left
// for (lone_questions.go). A lead that is there again is told of the question itself.
func quiet(r ledger.Request) bool {
	_, is := questionOf(r.KeyOf())
	return is
}

// remindAt is when a request that asks nobody more is brought to mind the first time: after the last word to anybody.
func (q *Requests) remindAt(r ledger.Request, now time.Time) time.Time {
	last := r.Created
	for _, p := range r.People {
		last = later(last, p.At)
		if p.Chat != ledger.ChatNone {
			last = later(last, p.Due)
		}
	}
	return q.remindAfter(r, last, now)
}

// remindStep is the pause between the reminders of r. What is due within half of it goes along with others.
func (q *Requests) remindStep(r ledger.Request) time.Duration {
	step := q.Clock.Filled().Remind
	if r.Urgent {
		step = min(step, remindUrgent)
	}
	return step
}

// remindAfter is a pause after from, not before now, and in no quiet hours unless it is about production.
func (q *Requests) remindAfter(r ledger.Request, from, now time.Time) time.Time {
	return q.Clock.After(later(now, from.Add(q.remindStep(r))), 0, r.Urgent && r.Production)
}

// reminded is what a round at now writes on a request.
func (q *Requests) reminded(r ledger.Request, now time.Time) ledger.Reminded {
	n := r.Reminds
	if n < remindMost && q.Clock.Local(r.Reminded).Format(time.DateOnly) != q.Clock.Local(now).Format(time.DateOnly) {
		n = 0
	}
	n = min(n+1, remindMost)
	next := q.remindAfter(r, now, now)
	if n == remindMost {
		next = q.Clock.Morning(now)
	}
	return ledger.Reminded{ID: r.ID, Was: r.Remind, Next: next, Count: n}
}

// remind asks everybody again who was asked something that holds work, once nobody more can be asked: each person in one
// message for all of theirs. The round is on the ledger before anything goes out.
func (q *Requests) remind(ctx context.Context) error {
	now := q.now()
	l, err := q.db().RemindRequests(now.Add(q.Clock.Filled().Remind / 2))
	if err != nil || len(l) == 0 {
		return err
	}
	due := false
	var round []ledger.Request
	goesOn := map[string]bool{"": true} // projects
	for _, r := range l {
		if _, ok := goesOn[r.Project]; !ok {
			var e error
			if goesOn[r.Project], e = q.goesOn(r.Project); e != nil {
				return errors.Join(err, e)
			}
		}
		switch at := r.Remind; {
		case !goesOn[r.Project]: // nothing stands still by it; one that is active again is looked at anew
		case !holdsWork(r) || quiet(r):
			err = errors.Join(err, q.db().SetRemind(r.ID, time.Time{}))
		case at.IsZero() && r.Reminds < 0: // it is older than the reminders: not in the minutes of an update
			err = errors.Join(err, q.db().SetRemind(r.ID, q.Clock.Morning(now.Add(time.Hour))))
		case at.IsZero():
			err = errors.Join(err, q.db().SetRemind(r.ID, q.remindAt(r, now)))
		case q.Clock.After(now, 0, r.Urgent && r.Production).After(now):
			if !at.After(now) { // fleetd was away in between
				err = errors.Join(err, q.db().SetRemind(r.ID, q.Clock.After(now, 0, false)))
			}
		case at.After(now.Add(q.remindStep(r) / 2)):
		default:
			due = due || !at.After(now)
			round = append(round, r)
		}
	}
	if !due {
		return err
	}
	all, e := q.N.people()
	if e != nil {
		return errors.Join(err, e)
	}
	type person struct {
		email      string
		chat, loud bool
		old        bool // something of theirs is older than the reminders
		of         []ledger.Request
	}
	people := map[string]*person{}
	var rs []ledger.Reminded
	for _, r := range round {
		var may []ledger.RequestPerson
		var bad error
		for _, p := range r.People {
			ok, e := q.mayRead(ctx, r, p.Login, all)
			bad = errors.Join(bad, e)
			if ok {
				may = append(may, p)
			}
		}
		if bad != nil && len(may) == 0 {
			err = errors.Join(err, fmt.Errorf("request %d: who may be reminded: %w", r.ID, bad), q.db().SetRemind(r.ID, now.Add(remindLater)))
			continue
		}
		rs = append(rs, q.reminded(r, now))
		for _, p := range may {
			x := people[p.Login]
			if x == nil {
				x = &person{}
				people[p.Login] = x
			}
			x.of, x.loud, x.old = append(x.of, r), x.loud || r.Urgent && r.Production, x.old || r.Reminds < 0
			// By the same ways as before: a chat that the request did not go to, or did not reach, gets no reminder of it.
			if q.Chat != nil && p.Chat != ledger.ChatNone && p.Error == "" && mailable(p.Email) && q.Clock.InChat(p.Login, p.Email) {
				x.chat, x.email = true, p.Email
			}
		}
	}
	var ms []ledger.Reminder
	notes := map[string]ledger.Notification{}
	old, nth := 0, 0
	for _, x := range people {
		if x.old {
			old++
		}
	}
	for _, login := range slices.Sorted(maps.Keys(people)) {
		x, at := people[login], now
		if x.old { // not all people at once
			at = now.Add(remindSpread * time.Duration(nth) / time.Duration(old))
			nth++
		}
		m := ledger.Reminder{Key: ledger.ReminderKey(login, x.loud, now), Login: login, Email: x.email, At: now}
		if x.chat {
			m.Chat, m.Due = ledger.ChatWaits, at
		}
		for _, r := range x.of {
			m.Requests = append(m.Requests, r.ID)
		}
		m.Asks = m.Chat != "" && q.Callback != "" && slices.ContainsFunc(x.of, saysAnswered)
		title, body, e := q.reminderWords(x.of, now)
		if e != nil {
			return errors.Join(err, e)
		}
		ms, notes[m.Key] = append(ms, m), ledger.Notification{Kind: kindOfAll(x.of), Title: title, Body: body, Due: at}
	}
	_, e = q.db().Remind(rs, ms, notes, now) // when one ended just now, the next step looks again
	return errors.Join(err, e)
}

// kindOfAll is the kind that a reminder is told as: people's settings are about these.
func kindOfAll(l []ledger.Request) string {
	for _, r := range l {
		if r.Kind != l[0].Kind {
			return fleetapi.NotifyQuestion
		}
	}
	return l[0].Kind
}

// reminderWords are a reminder's title and its body: what waits, since when, and what stands still by it.
func (q *Requests) reminderWords(l []ledger.Request, now time.Time) (title, body string, err error) {
	l = slices.Clone(l)
	slices.SortStableFunc(l, func(a, b ledger.Request) int { return a.Created.Compare(b.Created) })
	var b strings.Builder
	for i, r := range l {
		since, err := q.sinceWords(r, now)
		if err != nil {
			return "", "", err
		}
		name := r.Title
		if r.Project != "" {
			name = r.Project + ": " + name
		}
		if len(l) == 1 {
			if saysAnswered(r) {
				since += ". Answer it on GitHub; if you did, choose \"" + answeredLabel + "\" on it in the app"
			}
			return cut("Still waits for your answer: "+name, 300), since, nil
		}
		if i == remindLines {
			fmt.Fprintf(&b, "\n- and %d more", len(l)-i)
			break
		}
		b.WriteString("\n- " + cut(name, 200) + "\n  " + since)
	}
	return fmt.Sprintf("%d requests still wait for your answer", len(l)), strings.TrimPrefix(b.String(), "\n"), nil
}

func (q *Requests) sinceWords(r ledger.Request, now time.Time) (string, error) {
	at, today := q.Clock.Local(r.Created), q.Clock.Local(now)
	s := "asked at " + at.Format("15:04")
	if at.Format(time.DateOnly) != today.Format(time.DateOnly) {
		s = "asked on " + at.Format("2 Jan at 15:04")
	}
	if r.Project == "" {
		return s, nil
	}
	s += ", holds up " + r.Project
	if len(r.Holds) == 0 {
		return s, nil
	}
	plan, err := q.db().PlanTasks(r.Project, "")
	if err != nil {
		return "", err
	}
	n := 0
	for _, pt := range plan {
		if slices.Contains(r.Holds, pt.ID) && pt.State != ledger.PlanMerged && pt.State != ledger.PlanCancelled {
			n++
		}
	}
	switch n {
	case 0:
	case 1:
		s += ": 1 task"
	default:
		s += fmt.Sprintf(": %d tasks", n)
	}
	return s, nil
}

// goesOn says a project is active: nobody is reminded for one that is not.
func (q *Requests) goesOn(project string) (bool, error) {
	if project == "" {
		return true, nil
	}
	p, err := q.db().Project(project)
	if errors.Is(err, ledger.ErrNoProject) {
		return false, nil
	}
	return err == nil && p.State == ledger.ProjectActive, err
}

// openOf are the requests of a reminder that nobody answered yet, but those of a project that is not active.
func (q *Requests) openOf(m ledger.Reminder) (out []ledger.Request, err error) {
	of, err := q.db().RequestsByID(m.Requests)
	if err != nil {
		return nil, err
	}
	for _, id := range m.Requests {
		r, ok := of[id]
		if !ok || r.State != ledger.RequestOpen {
			continue
		}
		if on, err := q.goesOn(r.Project); err != nil {
			return nil, err
		} else if on {
			out = append(out, r)
		}
	}
	return out, nil
}

// remindChats brings reminders to chats, and takes out of the inboxes' what was answered meanwhile.
func (q *Requests) remindChats(ctx context.Context) error {
	now := q.now()
	stale, err := q.db().StaleReminders()
	for _, m := range stale {
		l, e := q.openOf(m)
		if e == nil && len(l) > 0 {
			var title, body string
			if title, body, e = q.reminderWords(l, now); e == nil {
				e = q.db().RewordReminder(m.Key, title, body)
			}
		}
		err = errors.Join(err, e)
	}
	if q.Chat == nil {
		return err
	}
	due, e := q.db().DueReminders(now)
	if e != nil || len(due) == 0 {
		return errors.Join(err, e)
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(q.stepFor, chatsFor))
	defer cancel()
	for _, m := range due {
		if ctx.Err() != nil {
			break // the rest is the next step's
		}
		err = errors.Join(err, q.remindChat(ctx, m, now))
	}
	return err
}

func (q *Requests) remindChat(ctx context.Context, m ledger.Reminder, now time.Time) error {
	if m.Chat == ledger.ChatClosing { // it has choices, and none is needed any more
		m.Tries++
		err := q.Chat.Close(ctx, m.Key, "Done: all of these are answered or withdrawn")
		if err == nil || errors.Is(err, outbound.ErrNoChat) || m.Tries > chatTries {
			m.Chat = ledger.ChatDone
		} else {
			m.Due = now.Add(min(time.Minute<<min(m.Tries, 5), 30*time.Minute))
		}
		_, e := q.db().SetReminder(m, ledger.ChatClosing)
		return errors.Join(err, e)
	}
	if open := q.Clock.After(now, 0, ledger.IsLoudReminder(m.Key)); open.After(now) {
		m.Due = open
		_, err := q.db().SetReminder(m, m.Chat)
		return err
	}
	l, err := q.openOf(m)
	if err != nil {
		return err
	}
	to := func(chat string) error {
		m.Chat = chat
		_, err := q.db().SetReminder(m, ledger.ChatWaits)
		return err
	}
	if len(l) == 0 || !q.Clock.InChat(m.Login, m.Email) {
		return to(ledger.ChatDone)
	}
	title, body, err := q.reminderWords(l, now)
	if err != nil {
		return err
	}
	// The try is on the ledger before it goes out. KARMAX sends the same key once, whatever becomes of fleetd.
	m.Tries++
	m.Due = now.Add(min(time.Minute<<min(m.Tries, 5), 30*time.Minute))
	if ok, err := q.db().SetReminder(m, ledger.ChatWaits); err != nil || !ok {
		return err
	}
	msg := outbound.PersonMessage{Email: m.Email, Key: m.Key, Text: cut(title+"\n\n"+body, mostChatText)}
	if slices.ContainsFunc(l, func(r ledger.Request) bool { return !saysAnswered(r) }) {
		msg.Text += "\n\nAnswer in the message that asked it, or in the app."
	}
	if m.Asks {
		q.askAnswered(&msg, m.Login, l)
	}
	err = q.Chat.Send(ctx, msg)
	switch {
	case err == nil:
		return to(ledger.ChatSent)
	case errors.Is(err, outbound.ErrNoChat) || m.Tries > chatTries:
		return to(ledger.ChatDone)
	case errors.Is(err, outbound.ErrQueued):
		return nil
	}
	return fmt.Errorf("the reminder to the chat of %s: %w", m.Login, err)
}

// askAnswered gives a reminder a choice for each request that is decided on GitHub: that it was. The token of one proves
// who says it of any.
func (q *Requests) askAnswered(msg *outbound.PersonMessage, login string, l []ledger.Request) {
	for _, r := range l {
		if !saysAnswered(r) || len(msg.Choices) == maxChoices {
			continue
		}
		i := slices.IndexFunc(r.People, func(p ledger.RequestPerson) bool { return p.Login == login })
		if i < 0 {
			continue
		}
		if msg.CallbackToken == "" {
			if r.People[i].Token == "" {
				continue
			}
			msg.Request, msg.CallbackToken = fmt.Sprint(r.ID), r.People[i].Token
			msg.CallbackURL = fmt.Sprintf("%s%s%d/chat", strings.TrimRight(q.Callback, "/"), fleetapi.PathRequest, r.ID)
		}
		msg.Choices = append(msg.Choices, outbound.PersonChoice{ID: fmt.Sprintf("%s:%d", answeredThere, r.ID), Label: cut(fmt.Sprintf("%s: %d %s", answeredLabel, r.ID, r.Title), 90)})
	}
	if len(msg.Choices) > 0 {
		msg.Text += "\n\nWhat is decided on GitHub is answered there. If you did that already, say so here, and nobody is reminded of it again."
	}
}

// showsReminder says a caller may read a reminder on this device: whole, or, when it names something that they may not
// read there, without its words.
func (n *Notifier) showsReminder(ctx context.Context, c *Caller, x *ledger.Notification, all func() (map[string]known, error)) (bool, error) {
	m, err := n.svc.DB.ReminderByKey(x.Key)
	if err != nil || m == nil || !strings.EqualFold(m.Login, c.Login) {
		return false, err
	}
	some, every := false, true
	var bad error
	for _, id := range m.Requests {
		ok, err := n.showsRequest(ctx, c, id, all)
		if err != nil && !errors.Is(err, errNotLooked) {
			return false, err
		}
		bad = errors.Join(bad, err)
		some, every = some || ok, every && ok
	}
	if !some {
		return false, bad
	}
	if !every {
		x.Title, x.Body = "Requests still wait for your answer", ""
	}
	return true, nil
}
