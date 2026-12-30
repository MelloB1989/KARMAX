package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// PeopleChat reaches people in their own chats (outbound.KarmaxPeople).
type PeopleChat interface {
	Send(ctx context.Context, m outbound.PersonMessage) error
	Close(ctx context.Context, key, text string) error
}

// FleetAsker brings the orchestrator what is asked about the fleet itself (daemon.Fleet).
type FleetAsker interface {
	AskOfFleet(ctx context.Context, from, project, text string, now time.Time) (orchestrator string, err error)
	NoOrchestrator() bool
}

// noOrchestrator says that there is nobody but the admins to ask about the fleet itself.
func noOrchestrator(ops Ops) bool {
	of, err := opsAs[FleetAsker](ops)
	return err == nil && of.NoOrchestrator()
}

// askOfFleet is a request of the kind fleet: a message to the orchestrator, which no person is told of.
func askOfFleet(ctx context.Context, ops Ops, in fleetapi.RequestAdd, asker string) (any, error) {
	if to := strings.ToLower(strings.TrimSpace(in.To)); to != "" && to != operatorRole {
		return nil, badRequest{fmt.Errorf("a request of the kind %s goes to the orchestrator: it names nobody", in.Kind)}
	}
	if len(in.Choices) > 0 || !in.Deadline.IsZero() || in.Key != "" || in.About != nil || len(in.Except) > 0 || in.Authority != "" {
		return nil, badRequest{fmt.Errorf("a request of the kind %s is words alone: no choices, deadline, key, about, authority or except", in.Kind)}
	}
	note := notify.Note{Title: notify.Line(in.Title), Body: notify.Text(in.Body), Link: in.Link}
	if err := note.Check(); err != nil {
		return nil, badRequest{err}
	}
	of, err := opsAs[FleetAsker](ops)
	if err != nil {
		return nil, err
	}
	now, text := time.Now(), note.Title
	for _, s := range []string{note.Body, note.Link} {
		if s != "" {
			text += "\n\n" + s
		}
	}
	to, err := of.AskOfFleet(ctx, asker, in.Project, text, now)
	if err != nil {
		return nil, err
	}
	return fleetapi.Request{Notification: fleetapi.Notification{Kind: in.Kind, Title: note.Title, Body: note.Body, Link: note.Link, At: now,
		RequestInfo: &fleetapi.RequestInfo{State: ledger.RequestTold}},
		Project: in.Project, Asker: asker, Created: now, People: []fleetapi.RequestAsked{{Person: fleetapi.Person{Name: to}, At: now}}}, nil
}

// RequestAskers is what fleetd's core does for requests (daemon.Fleet).
type RequestAskers interface {
	TellAsker(ctx context.Context, asker, project, text string, last bool, now time.Time) error
	SetContacts(id string, in []fleetapi.Contact, now time.Time) ([]fleetapi.Contact, error)
}

// Requests asks people things, on the inboxes of a Notifier.
type Requests struct {
	N     *Notifier
	Clock config.Requests
	Tell  RequestAskers
	// Chat is nil without one. Callback is fleetd's API as KARMAX reaches it, "" when no answer can come from there.
	Chat     PeopleChat
	Callback string
	// Questions is nil where no question of an agent becomes a request (lone_questions.go).
	Questions LoneQuestions
	Log       func(format string, a ...any)
	Now       func() time.Time // a test's own

	stepFor time.Duration // a test's own chatsFor

	mu    sync.Mutex
	again map[int64]time.Time // when an asker who could not be told is tried again

	unanswerable map[int64]bool // the open requests whose asker heard that nobody can answer; Step alone uses it
}

const (
	requestsEvery  = 5 * time.Second
	chatsFor       = 20 * time.Second // how long one step brings things to chats, or tells askers: the clock waits for it
	operatorRole   = "operator"
	maxChoices     = 10
	maxAnswer      = 4000
	mostRequests   = 200              // in one list
	tellAgainAfter = time.Minute      // an asker who could not be told
	tellAskerFor   = 15 * time.Minute // then the operator is told instead
	urgentTurn     = 15 * time.Minute // between the chats of two operators, of what is urgent
	chatTries      = 300              // of a message that does not get through: at least 15 hours
	queuedAgain    = 3 * time.Minute
	mostChatText   = 3000
)

func (q *Requests) now() time.Time {
	if q.Now != nil {
		return q.Now()
	}
	return time.Now()
}

func (q *Requests) db() *ledger.DB { return q.N.svc.DB }

// clean is words without secrets.
func (q *Requests) clean(s string) string {
	if q.N.svc.Clean == nil {
		return s
	}
	return q.N.svc.Clean(s)
}

// waits says a kind of request waits for an answer.
func waits(kind string) bool {
	return !slices.Contains([]string{fleetapi.RequestUpdate, fleetapi.RequestDeploy, fleetapi.RequestLive}, kind)
}

// classOf is the class of notifications that a kind of request is told as: people's settings are about these.
func classOf(kind string) string {
	switch {
	case kind == fleetapi.RequestApproval:
		return fleetapi.NotifyApproval
	case waits(kind):
		return fleetapi.NotifyQuestion
	}
	return fleetapi.NotifyChange
}

var usualChoices = map[string][]ledger.RequestChoice{
	fleetapi.RequestApproval: {{ID: "approve", Label: "Approve"}, {ID: "reject", Label: "Reject", NeedsReason: true}},
	fleetapi.RequestUAT:      {{ID: "pass", Label: "Pass"}, {ID: "fail", Label: "Fail", NeedsReason: true}},
	fleetapi.RequestReview:   {{ID: "approve", Label: "Approve"}, {ID: "changes", Label: "Ask for changes", NeedsReason: true}},
}

// maxWhy is how long the reason of a suggestion is, in characters.
const maxWhy = 160

// harmless says a kind asks for no decision: it can be asked again, and one's own words answer it. Who is blocked asks for help.
func harmless(kind string) bool {
	return kind == fleetapi.RequestQuestion || kind == fleetapi.RequestBlocked
}

// ownWords says that words alone answer r.
func ownWords(r ledger.Request) bool {
	return waits(r.Kind) && r.Authority == fleetapi.AuthorityFleet && (len(r.Choices) == 0 || harmless(r.Kind))
}

// ready checks what is asked, and is it as the ledger keeps it: without its people.
func (q *Requests) ready(in fleetapi.RequestAdd, asker, key string, now time.Time) (ledger.Request, error) {
	bad := func(format string, a ...any) (ledger.Request, error) {
		return ledger.Request{}, badRequest{fmt.Errorf(format, a...)}
	}
	kinds := []string{fleetapi.RequestQuestion, fleetapi.RequestApproval, fleetapi.RequestUAT, fleetapi.RequestReview, fleetapi.RequestBlocked,
		fleetapi.RequestUpdate, fleetapi.RequestDeploy, fleetapi.RequestLive}
	if !slices.Contains(kinds, in.Kind) {
		return bad("kind %q: want one of %s", in.Kind, strings.Join(kinds, ", "))
	}
	r := ledger.Request{Asker: asker, Project: in.Project, Kind: in.Kind, Topic: notify.Line(in.Topic), Link: in.Link, Urgent: in.Urgent,
		Authority: cmp.Or(in.Authority, fleetapi.AuthorityFleet), Created: now, State: ledger.RequestTold}
	if !slices.Contains([]string{fleetapi.AuthorityFleet, fleetapi.AuthorityKarmax, fleetapi.AuthorityGitHub}, r.Authority) {
		return bad("authority %q: want fleet, karmax or github", in.Authority)
	}
	if len(key) > 300 {
		return bad("a key of %d bytes: at most 300", len(key))
	}
	if !who.OneLine(key) {
		return bad("a key is one line, without control characters")
	}
	r.Key = key
	note, err := q.N.svc.Ready(notify.Note{Kind: classOf(in.Kind), Title: in.Title, Body: notify.Text(in.Body), Link: in.Link})
	if err != nil {
		return ledger.Request{}, badRequest{err}
	}
	r.Title, r.Body = note.Title, note.Body
	if in.About != nil {
		r.About = ledger.RequestAbout{Type: notify.Line(in.About.Type), Ref: notify.Line(in.About.Ref), Version: notify.Line(in.About.Version)}
	}
	for _, x := range []struct {
		name, s string
		most    int
	}{{"topic", r.Topic, 200}, {"about.type", r.About.Type, 60}, {"about.ref", r.About.Ref, 300}, {"about.version", r.About.Version, 1000}} {
		if len(x.s) > x.most {
			return bad("%s of %d bytes: at most %d", x.name, len(x.s), x.most)
		}
	}
	if len(in.Except) > maxExcept {
		return bad("except has %d people: at most %d", len(in.Except), maxExcept)
	}
	for _, x := range in.Except {
		if x = strings.ToLower(strings.TrimSpace(x)); x == "" || len(x) > 300 || !who.OneLine(x) {
			return bad("except %q: want a login or an email", cut(x, 60))
		}
		r.Except = append(r.Except, x)
	}
	if in.Production && !in.Urgent {
		return bad("production is of what is urgent: say urgent too")
	}
	r.Production = in.Production
	if err := q.holds(&r, in.Holds); err != nil {
		return ledger.Request{}, err
	}
	if !waits(in.Kind) {
		if len(in.Choices) > 0 || !in.Deadline.IsZero() {
			return bad("a request of the kind %s waits for no answer: it has no choices and no deadline", in.Kind)
		}
		return r, nil
	}
	if len(in.Choices) > maxChoices {
		return bad("%d choices: at most %d", len(in.Choices), maxChoices)
	}
	harmless, suggested := harmless(in.Kind), false
	seen := map[string]bool{}
	for _, c := range in.Choices {
		if c.ID = strings.TrimSpace(c.ID); c.ID == "" || len(c.ID) > 60 || !who.OneLine(c.ID) || seen[c.ID] {
			return bad("choice %q: every choice needs a short id of its own, in one line", cut(c.ID, 60))
		}
		seen[c.ID] = true
		if c.Label = notify.Line(q.clean(c.Label)); len(c.Label) > 100 {
			return bad("choice %s: a label of %d bytes: at most 100", c.ID, len(c.Label))
		}
		if harmless && (c.Danger || fleetapi.Decides(c.ID)) {
			return bad("choice %s decides something, or cannot be undone: ask for it with the kind approval (fleetctl request --kind approval), not as a %s", c.ID, in.Kind)
		}
		c.Label = cmp.Or(c.Label, c.ID)
		if harmless && fleetapi.SaysDecision(c.Label) {
			return bad("choice %s reads %q, which decides something: ask for it with the kind approval (fleetctl request --kind approval), and with danger when it cannot be undone, not as a %s", c.ID, c.Label, in.Kind)
		}
		c.Why = notify.Line(q.clean(c.Why))
		switch {
		case c.Suggested && suggested:
			return bad("choice %s: another one is suggested already, and only one can be", c.ID)
		case c.Why != "" && !c.Suggested:
			return bad("choice %s: why is for the one that is suggested", c.ID)
		case utf8.RuneCountInString(c.Why) > maxWhy:
			return bad("choice %s: why of %d characters: at most %d", c.ID, utf8.RuneCountInString(c.Why), maxWhy)
		}
		suggested = suggested || c.Suggested
		r.Choices = append(r.Choices, ledger.RequestChoice(c))
	}
	if len(r.Choices) == 0 {
		r.Choices = usualChoices[in.Kind]
	}
	r.State, r.Deadline = ledger.RequestOpen, in.Deadline
	if r.Deadline.IsZero() {
		r.Deadline = now.Add(q.Clock.Filled().Expire)
	}
	if !r.Deadline.After(now) || r.Deadline.Sub(now) > config.MostExpire {
		return bad("deadline %s: want one from now to %s", r.Deadline.Format(time.RFC3339), config.MostExpire)
	}
	return r, nil
}

// holds checks the plan tasks that are said to wait for r's answer, and writes them on it.
func (q *Requests) holds(r *ledger.Request, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if r.Project == "" || !waits(r.Kind) {
		return badRequest{errors.New("holds are plan tasks of a project that wait for an answer: it needs a project, and a kind that waits")}
	}
	plan, err := q.db().PlanTasks(r.Project, "")
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id = strings.TrimSpace(id); !slices.ContainsFunc(plan, func(pt ledger.PlanTask) bool { return pt.ID == id }) {
			return badRequest{fmt.Errorf("holds %q: no plan task of %s (fleetctl project show %s)", cut(id, 60), r.Project, r.Project)}
		}
		if !slices.Contains(r.Holds, id) {
			r.Holds = append(r.Holds, id)
		}
	}
	return nil
}

// maxExcept bounds a request's Except.
const maxExcept = 100

// excepted says somebody is never asked r.
func excepted(r ledger.Request, login, email string) bool {
	return slices.ContainsFunc(r.Except, func(x string) bool { return strings.EqualFold(x, login) || strings.EqualFold(x, email) })
}

// askable are those of people who may be asked r.
func askable(r ledger.Request, people []ledger.RequestPerson) []ledger.RequestPerson {
	return slices.DeleteFunc(people, func(p ledger.RequestPerson) bool { return excepted(r, p.Login, p.Email) })
}

// repoTopic is the topic of a lead's request that names none, before the project's repo: contacts are asked
// about a repo with ask_about: [code:<repo>].
const repoTopic = "code:"

// lineOf are the contacts whom a request to one of them goes to, in order: those of its role, their backup, and who
// else is asked about its topic or kind.
func lineOf(l []ledger.Contact, role, topic, kind string) (out []ledger.Contact) {
	l = slices.Clone(l)
	slices.SortStableFunc(l, func(a, b ledger.Contact) int { return cmp.Compare(a.Order, b.Order) })
	about := func(c ledger.Contact) bool {
		return slices.ContainsFunc(c.AskAbout, func(s string) bool {
			return s != "" && (strings.EqualFold(s, topic) || strings.EqualFold(s, kind))
		})
	}
	add := func(is func(ledger.Contact) bool) {
		for _, c := range l {
			if is(c) && !slices.ContainsFunc(out, func(o ledger.Contact) bool { return o.ID() == c.ID() }) {
				out = append(out, c)
			}
		}
	}
	add(func(c ledger.Contact) bool { return c.Role == role && about(c) })
	add(func(c ledger.Contact) bool { return c.Role == role })
	add(func(c ledger.Contact) bool { return c.Role == role+"_backup" })
	add(about)
	return out
}

// askedAs is a contact as they are asked: by the login that the fleet knows them by, if it does.
func askedAs(c ledger.Contact, all map[string]known) ledger.RequestPerson {
	p := ledger.RequestPerson{Login: c.ID(), Email: c.Email, Name: c.Name, Role: c.Role}
	if k, ok := all[p.Login]; ok {
		p.Email, p.Name = cmp.Or(p.Email, k.Email), cmp.Or(p.Name, k.Name)
	}
	if p.Email == "" {
		p.Email = p.Login
	}
	return p
}

// isOperator says a login is one of the operators that requests go to: an admin, whom requests.operators names if it is set.
func (q *Requests) isOperator(all map[string]known, login string) bool {
	k := all[strings.ToLower(login)]
	return k.any(ofAdmin) && q.Clock.Names(login, k.Email)
}

// noOperator says that there is none, and ends in "to ask".
func (q *Requests) noOperator() string {
	if len(q.Clock.Operators) > 0 {
		return "none of requests.operators in fleet.yaml is an admin of this fleet: there is no operator to ask"
	}
	return "the fleet knows no operator to ask"
}

// operators are all of them.
func (q *Requests) operators(all map[string]known) (out []ledger.RequestPerson) {
	for login, k := range all {
		if q.isOperator(all, login) {
			out = append(out, ledger.RequestPerson{Login: login, Email: cmp.Or(k.Email, login), Name: k.Name, Role: operatorRole})
		}
	}
	slices.SortFunc(out, func(a, b ledger.RequestPerson) int { return strings.Compare(a.Login, b.Login) })
	return out
}

func mailable(s string) bool {
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s {
		return false
	}
	_, host, _ := strings.Cut(s, "@")
	return strings.Contains(host, ".")
}

// noAccess says somebody has no way into the fleet now: what is in their inbox reaches nobody.
func noAccess(all map[string]known, login string) bool {
	return len(all[strings.ToLower(login)].as) == 0
}

// unreached says a request went to nobody who can see it: neither here nor, as far as is known, in a chat.
func unreached(people []ledger.RequestPerson, all map[string]known) bool {
	return !slices.ContainsFunc(people, func(p ledger.RequestPerson) bool {
		return !noAccess(all, p.Login) || p.Chat != ledger.ChatNone && (p.Chat != ledger.ChatDone && p.Chat != ledger.ChatClosing || p.Error == "")
	})
}

// asking is people as a request asks them now: with what goes to their chats.
func (q *Requests) asking(r ledger.Request, people []ledger.RequestPerson, all map[string]known, now time.Time) []ledger.RequestPerson {
	out := slices.Clone(people)
	clock, turn := q.Clock.Filled(), 0
	for i := range out {
		p := &out[i]
		p.At = now
		// All operators are a group, unless there is but one and nobody was asked before: then it waits for them alone.
		group := p.Role == operatorRole && (len(people) > 1 || len(r.People) > 0) && clock.ChatGroup != config.ChatGroupNow
		switch {
		case q.Chat == nil:
			if noAccess(all, p.Login) {
				p.Error = "the fleet does not know them, and requests go to no chats"
			}
			continue
		case !clock.InChat(p.Login, p.Email):
			if noAccess(all, p.Login) {
				p.Error = "the fleet does not know them, and requests.chat_to does not name them"
			}
			continue
		case !waits(r.Kind) && !r.Urgent && !noAccess(all, p.Login): // nothing waits for them: their inbox has it
			continue
		case group && clock.ChatGroup == config.ChatGroupNever:
			continue
		case !mailable(p.Email):
			p.Error = "no email of theirs is known"
			continue
		}
		p.Chat = ledger.ChatWaits
		if r.Kind == fleetapi.RequestUpdate && !r.Urgent {
			p.Due = q.Clock.Digest(now)
			continue
		}
		p.Due = q.Clock.After(now, 0, r.Urgent)
		if group {
			first, step := later(now, q.Clock.After(r.Created, clock.NextAfter, false)), clock.NextAfter
			if r.Urgent {
				first, step = now, min(urgentTurn, clock.NextAfter)
			}
			p.Due = q.Clock.After(first, time.Duration(turn)*step, r.Urgent)
			turn++
		}
		if waits(r.Kind) && (r.Authority == fleetapi.AuthorityFleet || saysAnswered(r)) && q.Callback != "" {
			p.Token = newToken()
		}
	}
	return out
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never fails
	return hex.EncodeToString(b)
}

// errOtherWords is a request whose key somebody else took meanwhile, for something else.
var errOtherWords = errors.New("somebody asks something else under this key at the same time: try again")

// file asks a request's first people.
func (q *Requests) file(r ledger.Request, replaces int64, people []ledger.RequestPerson, all map[string]known, now time.Time) (*ledger.Request, bool, error) {
	r.People = q.asking(r, people, all, now)
	if r.Quiet {
		inAppAlone(r.People)
	}
	lost := unreached(r.People, all)
	if lost {
		r.Tell = ledger.TellUnheard
	}
	if waits(r.Kind) {
		first := q.Clock.After(now, 0, r.Urgent)
		if !r.Deadline.After(first) {
			return nil, false, badRequest{fmt.Errorf("deadline %s: nobody is asked before %s: want a later one, or make it urgent", r.Deadline.Format(time.RFC3339), first.Format(time.RFC3339))}
		}
		r.Next = q.Clock.After(now, q.Clock.Filled().NextAfter, r.Urgent)
		if lost {
			r.Next = q.Clock.After(now, 0, r.Urgent)
		}
	}
	if r.Quiet {
		r.Next = time.Time{} // all whom it may go to have it
	}
	push := now
	if r.Kind == fleetapi.RequestUpdate && !r.Urgent {
		push = q.Clock.Digest(now)
	}
	id, added, err := q.db().AddRequest(r, replaces, classOf(r.Kind), push)
	if err != nil {
		return nil, false, err
	}
	out, err := q.db().Request(id)
	if err == nil && !added && out.Version() != r.Version() {
		err = errOtherWords
	}
	return out, added, err
}

// inAppAlone keeps a request to people out of their chats.
func inAppAlone(people []ledger.RequestPerson) {
	for i := range people {
		p := &people[i]
		p.Chat, p.Token, p.Due = "", "", time.Time{}
	}
}

// filed does what files a request until nobody else takes its key meanwhile.
func filed(try func() (*ledger.Request, bool, error)) (r *ledger.Request, added bool, err error) {
	for range 20 {
		if r, added, err = try(); !errors.Is(err, errOtherWords) {
			return r, added, err
		}
	}
	return nil, false, conflict{err}
}

// before is the request that has r's key, if any; replaced says that r takes its place: it says something else, and the
// one before waits yet, or was about another version.
func (q *Requests) before(r ledger.Request) (was *ledger.Request, replaced bool, err error) {
	if r.Key == "" {
		return nil, false, nil
	}
	was, err = q.db().RequestByKey(r.Key)
	if errors.Is(err, ledger.ErrNoRequest) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	over := was.State != ledger.RequestOpen && was.State != ledger.RequestTold
	return was, was.Version() != r.Version() && (!over || was.About.Version != r.About.Version), nil
}

// Add asks what a request says, for asker.
func (q *Requests) Add(in fleetapi.RequestAdd, asker string) (*ledger.Request, bool, error) {
	return filed(func() (*ledger.Request, bool, error) { return q.add(in, asker, nil) })
}

// Change files an open request anew, with other words or for somebody else, in the place of the one before.
func (q *Requests) Change(was ledger.Request, in fleetapi.RequestChange) (*ledger.Request, error) {
	key := was.KeyOf()
	_, _, isExt := extKey(key)
	if _, isQuestion := questionOf(key); isExt || isQuestion {
		return nil, badRequest{errors.New("this request is an extension's or an agent's question: whoever made it changes it")}
	}
	to := in.To
	if to == "" {
		if to = was.Role; to == "" && len(was.People) > 0 {
			to = was.People[0].Login
		}
	}
	add := fleetapi.RequestAdd{To: to, Project: was.Project, Kind: was.Kind, Topic: was.Topic, Title: cmp.Or(in.Title, was.Title), Body: cmp.Or(in.Body, was.Body),
		Link: was.Link, Authority: was.Authority, Deadline: was.Deadline, Urgent: was.Urgent, Production: was.Production, Except: was.Except, Holds: was.Holds}
	if len(in.Holds) > 0 {
		add.Holds = in.Holds
	}
	for _, c := range was.Choices {
		add.Choices = append(add.Choices, fleetapi.RequestChoice(c))
	}
	if was.About != (ledger.RequestAbout{}) {
		about := fleetapi.RequestAbout(was.About)
		add.About = &about
	}
	r, _, err := q.add(add, was.Asker, &was)
	if errors.Is(err, ledger.ErrRequestOver) {
		return nil, conflict{err}
	}
	return r, err
}

// add files what in asks; it takes the place of changes, when that is one.
func (q *Requests) add(in fleetapi.RequestAdd, asker string, changes *ledger.Request) (*ledger.Request, bool, error) {
	now := q.now()
	key := ""
	if in.Key != "" {
		key = "a:" + asker + ":" + in.Key
	}
	if changes != nil {
		key = changes.Key
	}
	r, err := q.ready(in, asker, key, now)
	if err != nil {
		return nil, false, err
	}
	was, replaced := changes, changes != nil
	if r.Changes = replaced; !replaced {
		if was, replaced, err = q.before(r); err != nil {
			return nil, false, err
		}
	}
	var replaces int64
	if replaced {
		replaces = was.ID
	} else if was != nil { // asked before: whoever its people are now
		return was, false, nil
	}
	all, err := q.N.people()
	if err != nil {
		return nil, false, err
	}
	var contacts []ledger.Contact
	if in.Project != "" {
		p, err := q.db().ProjectPeople(in.Project)
		if errors.Is(err, ledger.ErrNoProject) {
			return nil, false, notFound{fmt.Errorf("project %s: %w", in.Project, err)}
		} else if err != nil {
			return nil, false, err
		}
		contacts = p.Contacts
	}
	to := strings.TrimSpace(in.To)
	if to == "" {
		return nil, false, badRequest{errors.New("to: want a role of the project's contacts, operator, or a person")}
	}
	var people []ledger.RequestPerson
	role := strings.ToLower(to)
	if !slices.ContainsFunc(contacts, func(c ledger.Contact) bool { return c.Role == role }) { // not a role: a contact by name
		var named []notify.Person
		for _, c := range contacts {
			if !slices.ContainsFunc(named, func(p notify.Person) bool { return p.Login == c.ID() }) {
				named = append(named, notify.Person{Login: c.ID(), Name: c.Name, Email: c.Email})
			}
		}
		switch l := notify.Find(named, to); {
		case role == operatorRole:
			people = q.operators(all)
		case len(l) > 1:
			return nil, false, badRequest{fmt.Errorf("%q fits %d contacts of %s: name one by login or email", to, len(l), in.Project)}
		case len(l) == 1:
			i := slices.IndexFunc(contacts, func(c ledger.Contact) bool { return c.ID() == l[0].Login })
			people, role = []ledger.RequestPerson{askedAs(contacts[i], all)}, contacts[i].Role
		case in.Project != "":
			return nil, false, badRequest{fmt.Errorf("%q is no role and nobody among the contacts of %s (fleetctl project show %s)", to, in.Project, in.Project)}
		default:
			var known []notify.Person
			for _, k := range all {
				known = append(known, k.Person)
			}
			l := notify.Find(known, to)
			if len(l) != 1 {
				return nil, false, badRequest{fmt.Errorf("%q fits %d people of this fleet: name one by login", to, len(l))}
			}
			people, role = []ledger.RequestPerson{{Login: l[0].Login, Email: cmp.Or(l[0].Email, l[0].Login), Name: l[0].Name}}, ""
		}
	} else {
		for _, c := range lineOf(contacts, role, r.Topic, r.Kind) {
			if people = askable(r, []ledger.RequestPerson{askedAs(c, all)}); len(people) > 0 {
				break
			}
		}
		if len(people) == 0 { // every contact is excepted
			people = q.operators(all)
		}
	}
	if people = askable(r, people); len(people) == 0 && len(r.Except) > 0 {
		return nil, false, badRequest{errors.New("nobody is left to ask: everybody it could go to is in except")}
	} else if len(people) == 0 {
		return nil, false, badRequest{errors.New(q.noOperator())}
	}
	r.Role = role
	return q.file(r, replaces, people, all, now)
}

// askNext asks the next people of an open request that waited long enough.
func (q *Requests) askNext(r ledger.Request, all map[string]known, now time.Time) error {
	people, _, next, err := q.after(r, all, now)
	if err != nil {
		return err
	}
	people = q.asking(r, people, all, now)
	if r.Quiet = quiet(r); r.Quiet {
		inAppAlone(people)
	}
	nobody := false
	switch {
	case len(people) > 0 && unreached(people, all):
		r.Tell, next = ledger.TellUnheard, q.Clock.After(now, 0, r.Urgent)
	case next.IsZero() && !q.hasOperator(r, all):
		r.Tell, nobody = ledger.TellUnheard, true
		if from, _, isExt := extKey(r.KeyOf()); isExt {
			q.Log("request %d of extension %s: no operator may use it: nobody more is asked", r.ID, from)
		}
	default:
		r.Tell = 0 // as it is
	}
	asked, err := q.db().AskMore(r, people, next, classOf(r.Kind), now)
	if err == nil && asked && nobody { // whoever asked is told by this
		q.toldUnanswerable(r.ID)
	}
	return err
}

// toldUnanswerable keeps nobodyAnswers from telling whoever asked again.
func (q *Requests) toldUnanswerable(id int64) {
	if q.unanswerable == nil {
		q.unanswerable = map[int64]bool{}
	}
	q.unanswerable[id] = true
}

// hasOperator says there is an operator to ask in the end.
func (q *Requests) hasOperator(r ledger.Request, all map[string]known) bool {
	from, _, isExt := extKey(r.KeyOf())
	return slices.ContainsFunc(q.operators(all), func(p ledger.RequestPerson) bool {
		return !excepted(r, p.Login, p.Email) && (!isExt || usesExt(all, p.Login, from))
	})
}

// after is who is asked next of a request, what they are together, and when the ones after them are.
func (q *Requests) after(r ledger.Request, all map[string]known, now time.Time) (people []ledger.RequestPerson, name string, next time.Time, err error) {
	asked := func(login string) bool {
		return slices.ContainsFunc(r.People, func(p ledger.RequestPerson) bool { return p.Login == login })
	}
	last := q.Clock.After(r.Created, q.Clock.Filled().OperatorsAfter, r.Urgent)
	if now.Before(last) && r.Project != "" {
		p, err := q.db().ProjectPeople(r.Project)
		if err != nil && !errors.Is(err, ledger.ErrNoProject) {
			return nil, "", next, err
		}
		from, _, isExt := extKey(r.KeyOf())
		for _, c := range lineOf(p.Contacts, r.Role, r.Topic, r.Kind) {
			if asked(c.ID()) || isExt && !usesExt(all, c.ID(), from) {
				continue
			}
			if next = q.Clock.After(now, q.Clock.Filled().NextAfter, r.Urgent); next.After(last) {
				next = last
			}
			x := askedAs(c, all)
			if excepted(r, x.Login, x.Email) {
				continue
			}
			return []ledger.RequestPerson{x}, cmp.Or(x.Name, x.Login), next, nil
		}
	}
	from, _, isExt := extKey(r.KeyOf())
	for _, p := range q.operators(all) {
		if !asked(p.Login) && !excepted(r, p.Login, p.Email) && (!isExt || usesExt(all, p.Login, from)) {
			people = append(people, p)
		}
	}
	if now.Before(last) && !unreached(r.People, all) { // with nobody reached there is nobody to wait for
		if len(people) == 0 && q.hasOperator(r, all) {
			return nil, "", time.Time{}, nil // all of them were asked: they are reminded (reminders.go)
		}
		return nil, "", last, nil
	}
	return people, "the operators", time.Time{}, nil
}

// usesExt says a login may use an extension, on any device of theirs.
func usesExt(all map[string]known, login, extension string) bool {
	return all[strings.ToLower(login)].any(func(c *Caller) bool { return c.uses(extension) })
}

// extKey takes the key of an extension's request apart.
func extKey(key string) (extension, of string, ok bool) {
	rest, ok := strings.CutPrefix(key, "x:")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, ":")
}

// ofOperators says a request went to the operators.
func ofOperators(r ledger.Request) bool {
	return r.Role == operatorRole || slices.ContainsFunc(r.People, func(p ledger.RequestPerson) bool { return p.Role == operatorRole })
}

// still says somebody who was asked is one to ask yet: a contact of the project, an operator, or whom a name meant.
func (q *Requests) still(r ledger.Request, login string, all map[string]known) (bool, error) {
	i := slices.IndexFunc(r.People, func(p ledger.RequestPerson) bool { return strings.EqualFold(p.Login, login) })
	if i < 0 {
		return false, nil
	}
	p := r.People[i]
	if p.Role == operatorRole && q.isOperator(all, p.Login) {
		return true, nil
	}
	unnamed := p.Role == operatorRole && !q.Clock.Names(p.Login, p.Email) // a contact yet, when a project calls a role of its own so
	if p.Role == "" {
		return len(all[p.Login].as) > 0, nil
	}
	if r.Project == "" {
		return false, nil
	}
	now, err := q.db().ProjectPeople(r.Project)
	if errors.Is(err, ledger.ErrNoProject) {
		return false, nil
	}
	return slices.ContainsFunc(now.Contacts, func(c ledger.Contact) bool {
		return c.ID() == p.Login && (!unnamed || c.Role == operatorRole)
	}), err
}

// howEnded says how a request ended, for people.
func howEnded(r ledger.Request, name func(string) string) string {
	a := r.Answer
	switch r.State {
	case ledger.RequestAnswered:
		s := "Done by " + cmp.Or(name(a.By), a.By, "somebody")
		if a.Surface != "" {
			s += ", answered in " + a.Surface
		}
		if a.Choice != "" {
			s += ": " + labelOf(r, a.Choice)
		}
		return s
	case ledger.RequestExpired:
		return "Nobody answered in time"
	}
	return "Withdrawn: no answer is needed any more"
}

func labelOf(r ledger.Request, choice string) string {
	if choice == answeredThere && saysAnswered(r) {
		return answeredLabel
	}
	for _, c := range r.Choices {
		if c.ID == choice {
			return c.Label
		}
	}
	return choice
}

// answer takes one person's answer; by is their login. A version is that of the item they saw, "" for any.
func (q *Requests) answer(id int64, by, surface, choice, text, version string) (*ledger.Request, error) {
	r, err := q.db().Request(id)
	if err != nil {
		return nil, noRequest(err)
	}
	now := q.now()
	choice, text = strings.TrimSpace(choice), notify.Text(q.clean(text))
	over := func(r *ledger.Request) (*ledger.Request, error) {
		// The same answer again is a client that did not hear the first time.
		if r.State == ledger.RequestAnswered && r.Answer.By == by && r.Answer.Choice == choice && r.Answer.Words == text {
			return r, nil
		}
		return nil, conflict{errors.New(howEnded(*r, q.N.nameOf))}
	}
	switch {
	case !waits(r.Kind):
		return nil, badRequest{errors.New("it only tells something: there is nothing to answer")}
	case r.Authority != fleetapi.AuthorityFleet && !(choice == answeredThere && saysAnswered(*r)):
		return nil, forbidden{fmt.Errorf("this is decided in %s, not here: %s", r.Authority, r.Link)}
	case r.State != ledger.RequestOpen:
		return over(r)
	case version != "" && version != r.Version():
		return nil, conflict{errors.New("this has changed since you saw it: look again")}
	case !r.Deadline.After(now):
		return nil, conflict{errors.New("Nobody answered in time")}
	case strings.EqualFold(r.Asker, by):
		return nil, forbidden{errors.New("nobody answers what they asked themselves")}
	case len(text) > maxAnswer:
		return nil, badRequest{fmt.Errorf("an answer of %d bytes: at most %d", len(text), maxAnswer)}
	}
	if choice == answeredThere && saysAnswered(*r) {
		// It ends here, and whoever asked looks there.
	} else if len(r.Choices) == 0 {
		if choice != "" {
			return nil, badRequest{fmt.Errorf("choice %q: it offers none; answer in words", cut(choice, 60))}
		}
		if text == "" {
			return nil, badRequest{errors.New("an answer needs words")}
		}
	} else if choice != "" || text == "" || !ownWords(*r) {
		i := slices.IndexFunc(r.Choices, func(c ledger.RequestChoice) bool { return c.ID == choice })
		if i < 0 {
			var ids []string
			for _, c := range r.Choices {
				ids = append(ids, c.ID)
			}
			return nil, badRequest{fmt.Errorf("choice %q: want one of %s", cut(choice, 60), strings.Join(ids, ", "))}
		}
		if r.Choices[i].NeedsReason && text == "" {
			return nil, badRequest{fmt.Errorf("%s needs a reason", r.Choices[i].Label)}
		}
	}
	closed, err := q.db().CloseRequest(id, ledger.RequestAnswered, ledger.RequestAnswer{Choice: choice, Words: text, By: by, Surface: surface}, true, now)
	if err != nil {
		return nil, err
	}
	if r, err = q.db().Request(id); err != nil {
		return nil, noRequest(err)
	}
	if !closed { // somebody was faster
		return over(r)
	}
	return r, nil
}

func noRequest(err error) error {
	if errors.Is(err, ledger.ErrNoRequest) {
		return notFound{err}
	}
	return err
}

// Run keeps the clock, tells askers, and brings requests to chats.
func (q *Requests) Run(ctx context.Context) {
	t := time.NewTicker(requestsEvery)
	defer t.Stop()
	for {
		if err := q.Step(ctx); err != nil && ctx.Err() == nil {
			q.Log("requests: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Step does what is due now.
func (q *Requests) Step(ctx context.Context) error {
	return errors.Join(q.unnamed(), q.clock(), q.loneQuestions(ctx), q.askers(ctx), q.chats(ctx), q.remind(ctx), q.remindChats(ctx))
}

// unnamed takes those off the open requests who were asked as operators and whom requests.operators does not name (any
// more), without a word to them. When no operator is left on one, the named are asked now. While none of the named is an
// admin nobody is taken off, and whoever asked is told of what nobody can answer.
func (q *Requests) unnamed() error {
	if len(q.Clock.Operators) == 0 {
		return nil
	}
	l, err := q.db().OpenAsked(operatorRole)
	if err != nil || len(l) == 0 {
		return err
	}
	all, err := q.N.people()
	if err != nil {
		return err
	}
	if len(q.operators(all)) == 0 {
		return q.nobodyAnswers(l, all)
	}
	l = slices.DeleteFunc(l, func(p ledger.RequestPerson) bool { return q.Clock.Names(p.Login, p.Email) })
	of := map[int64][]string{}
	for _, p := range l {
		of[p.Request] = append(of[p.Request], p.Login)
	}
	for _, id := range slices.Sorted(maps.Keys(of)) {
		r, e := q.db().Request(id)
		if e != nil {
			err = errors.Join(err, e)
			continue
		}
		var off []string
		for _, login := range of[id] {
			ok, e := q.still(*r, login, all)
			if err = errors.Join(err, e); e == nil && !ok {
				off = append(off, login)
			}
		}
		if len(off) == 0 {
			continue
		}
		var next time.Time
		if !slices.ContainsFunc(r.People, func(p ledger.RequestPerson) bool { return p.Role == operatorRole && q.isOperator(all, p.Login) }) {
			next = q.Clock.After(q.now(), 0, r.Urgent)
		}
		err = errors.Join(err, q.db().TakeOff(id, operatorRole, off, next))
	}
	return err
}

// nobodyAnswers has whoever asked told, once while fleetd runs, of each request of these people that asks nobody more and
// that none of its people may answer now.
func (q *Requests) nobodyAnswers(l []ledger.RequestPerson, all map[string]known) (err error) {
	for _, p := range l {
		if q.unanswerable[p.Request] {
			continue
		}
		r, e := q.db().Request(p.Request)
		if e != nil {
			err = errors.Join(err, e)
			continue
		}
		if !waits(r.Kind) || !r.Next.IsZero() { // the asker of one that asks more yet is told when its turn comes
			continue
		}
		can := false
		for _, x := range r.People {
			ok, e := q.still(*r, x.Login, all)
			err = errors.Join(err, e)
			can = can || ok || e != nil
		}
		if can {
			continue
		}
		if e := q.db().RequestUnheard(r.ID); e != nil {
			err = errors.Join(err, e)
			continue
		}
		q.toldUnanswerable(r.ID)
	}
	return err
}

func (q *Requests) clock() error {
	now := q.now()
	due, err := q.db().DueRequests(now)
	if err != nil || len(due) == 0 {
		return err
	}
	all, err := q.N.people()
	if err != nil {
		return err
	}
	for _, r := range due {
		if !r.Deadline.IsZero() && !r.Deadline.After(now) {
			_, e := q.db().CloseRequest(r.ID, ledger.RequestExpired, ledger.RequestAnswer{}, true, now)
			err = errors.Join(err, e)
			continue
		}
		err = errors.Join(err, q.askNext(r, all, now))
	}
	return err
}

// askers tells whoever asked how it ended, or that somebody was not reached.
func (q *Requests) askers(ctx context.Context) error {
	l, err := q.db().UntoldRequests()
	if err != nil || len(l) == 0 {
		return err
	}
	all, err := q.N.people()
	if err != nil {
		return err
	}
	now, start := q.now(), time.Now()
	for _, r := range l {
		if ctx.Err() != nil || time.Since(start) > cmp.Or(q.stepFor, chatsFor) {
			break // the rest is the next step's
		}
		q.mu.Lock()
		wait := now.Before(q.again[r.ID])
		q.mu.Unlock()
		if wait || r.Tell == ledger.TellUnheard && !r.Next.IsZero() && !r.Next.After(now) { // the next are asked first
			continue
		}
		if id, ok := questionOf(r.KeyOf()); ok {
			if e := q.answerQuestion(ctx, id, r, now); e != nil {
				q.mu.Lock()
				if q.again == nil {
					q.again = map[int64]time.Time{}
				}
				q.again[r.ID] = now.Add(tellAgainAfter)
				q.mu.Unlock()
				err = errors.Join(err, fmt.Errorf("request %d: the answer did not reach %s: %w", r.ID, r.Asker, e))
				continue
			}
		} else if _, _, isExt := extKey(r.KeyOf()); !isExt {
			text := fmt.Sprintf("Your request %d (%s) %q: ", r.ID, r.Kind, r.Title)
			if r.Tell == ledger.TellUnheard {
				text += q.unheard(r, all)
			} else {
				text += strings.TrimSuffix(howEnded(r, q.N.nameOf), ".") + "."
			}
			if r.About.Ref != "" {
				text += fmt.Sprintf(" It was about %s.", strings.TrimSuffix(r.About.Ref+"@"+r.About.Version, "@"))
			}
			if r.Answer.Words != "" {
				text += "\nIn their words:\n" + r.Answer.Words
			}
			if e := q.Tell.TellAsker(ctx, r.Asker, r.Project, text, r.Tell == ledger.TellEnd && now.Sub(r.Answer.At) > tellAskerFor, now); e != nil {
				q.mu.Lock()
				if q.again == nil {
					q.again = map[int64]time.Time{}
				}
				q.again[r.ID] = now.Add(tellAgainAfter)
				q.mu.Unlock()
				err = errors.Join(err, fmt.Errorf("request %d: %s was not told: %w", r.ID, r.Asker, e))
				continue
			}
		}
		q.mu.Lock()
		delete(q.again, r.ID)
		q.mu.Unlock()
		err = errors.Join(err, q.db().RequestWasTold(r.ID, r.Tell))
	}
	return err
}

// unheard says whom a request did not reach, and who is asked instead.
func (q *Requests) unheard(r ledger.Request, all map[string]known) string {
	var out []string
	for _, p := range r.People {
		if unreached([]ledger.RequestPerson{p}, all) {
			out = append(out, fmt.Sprintf("it did not reach %s (%s).", cmp.Or(p.Name, p.Login), cmp.Or(strings.TrimSuffix(p.Error, "."), "the fleet does not know them")))
		}
	}
	switch {
	case !waits(r.Kind):
	case !r.Next.IsZero():
		_, name, _, err := q.after(r, all, r.Next)
		if err != nil || name == "" {
			name = "the operators"
		}
		out = append(out, fmt.Sprintf("Next: %s, at %s.", name, r.Next.Format("2006-01-02 15:04 MST")))
	case !q.hasOperator(r, all):
		out = append(out, "The fleet knows no operator whom it may ask: nobody more is asked, and it stays open until "+r.Deadline.Format("2006-01-02 15:04 MST")+".")
	}
	return strings.Join(out, " ")
}

// chats brings what is due to people's chats. A person's updates of a day are one message.
func (q *Requests) chats(ctx context.Context) error {
	if q.Chat == nil {
		return nil
	}
	now := q.now()
	due, err := q.db().DueChats(now)
	if err != nil || len(due) == 0 {
		return err
	}
	var ids []int64
	for _, p := range due {
		ids = append(ids, p.Request)
	}
	of, err := q.db().RequestsByID(ids)
	if err != nil {
		return err
	}
	all, err := q.N.people()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(q.stepFor, chatsFor))
	defer cancel()
	digests := map[string][]ledger.RequestPerson{}
	for _, p := range due {
		if ctx.Err() != nil { // the rest is due yet, and comes first in the next step
			return err
		}
		r, ok := of[p.Request]
		if !ok {
			continue
		}
		if p.Chat == ledger.ChatWaits {
			may, e := q.mayRead(ctx, r, p.Login, all)
			if e != nil { // it cannot be said now
				err = errors.Join(err, q.later(p, e, all, now))
				continue
			}
			if !may || !q.Clock.InChat(p.Login, p.Email) {
				why := "they may not read it any more"
				if may {
					why = "requests.chat_to does not name them any more"
				}
				if p.Tries > 0 && p.ChatKey == chatKey(r, p) { // it may be out
					err = errors.Join(err, q.stands(p, ledger.ChatClosing, "sending it to their chat did not go through, and "+why))
				} else {
					err = errors.Join(err, q.stands(p, ledger.ChatDone, why))
				}
				if noAccess(all, p.Login) { // the chat was the only way to them
					err = errors.Join(err, q.noChat(r, p, all, now))
				}
				continue
			}
			if r.Kind == fleetapi.RequestUpdate && !r.Urgent {
				digests[p.Login] = append(digests[p.Login], p)
				continue
			}
			if open := q.Clock.After(now, 0, r.Urgent); open.After(now) { // e.g. one that did not get through before the night
				p.Due = open
				_, e := q.db().SetChat(p, p.Chat)
				err = errors.Join(err, e)
				continue
			}
		}
		err = errors.Join(err, q.chat(ctx, r, p, all, now))
	}
	for _, l := range digests {
		if ctx.Err() != nil {
			return err
		}
		err = errors.Join(err, q.digest(ctx, of, l, all, now))
	}
	return err
}

// chat brings one request to one chat, or says there that it is done.
func (q *Requests) chat(ctx context.Context, r ledger.Request, p ledger.RequestPerson, all map[string]known, now time.Time) error {
	if p.Chat == ledger.ChatClosing {
		if r.State != ledger.RequestOpen && r.State != ledger.RequestTold {
			p.Error = "" // of a try before. While it is open, it is why they are left out: whoever asked may yet have to be told
		}
		if err := q.Chat.Close(ctx, p.ChatKey, howEnded(r, q.N.nameOf)); err != nil && !errors.Is(err, outbound.ErrNoChat) {
			return q.later(p, err, all, now)
		}
		return q.stands(p, ledger.ChatDone, p.Error)
	}
	// The key is on the ledger, with a try, before anything goes out: what may have gone out is closed later, too.
	p.ChatKey = chatKey(r, p)
	p.Tries++
	if ok, err := q.db().SetChat(p, ledger.ChatWaits); err != nil || !ok {
		return err
	}
	m := outbound.PersonMessage{Email: p.Email, Text: chatWords(r), Link: r.Link, Key: p.ChatKey, Request: fmt.Sprint(r.ID)}
	if !strings.HasPrefix(m.Link, "https://") { // a path is the app's
		m.Link = ""
	}
	if p.Token != "" && r.Authority == fleetapi.AuthorityFleet {
		for _, c := range r.Choices {
			m.Choices = append(m.Choices, outbound.PersonChoice{ID: c.ID, Label: c.Label, NeedsReason: c.NeedsReason, Danger: c.Danger})
		}
		m.Reply = len(m.Choices) == 0
		m.Harmless = r.Kind == fleetapi.RequestQuestion // it can be asked again; an approval, a sign-off or a review cannot be taken back
		m.CallbackURL, m.CallbackToken = fmt.Sprintf("%s%s%d/chat", strings.TrimRight(q.Callback, "/"), fleetapi.PathRequest, r.ID), p.Token
	}
	err := q.Chat.Send(ctx, m)
	if errors.Is(err, outbound.ErrNoChat) {
		return errors.Join(q.stands(p, ledger.ChatDone, cut(err.Error(), 300)), q.noChat(r, p, all, now))
	}
	if err != nil {
		return q.later(p, err, all, now)
	}
	return q.stands(p, ledger.ChatSent, "")
}

func chatKey(r ledger.Request, p ledger.RequestPerson) string {
	return ledger.RequestKey(r.ID) + ":" + p.Login
}

func chatWords(r ledger.Request) string {
	s := r.Title
	if r.Project != "" {
		s = r.Project + ": " + s
	}
	if waits(r.Kind) && r.Authority != fleetapi.AuthorityFleet { // no answer is taken here, so its title and link are enough
		return cut(s, 600) + "\n\nPlease answer it there, in " + map[string]string{fleetapi.AuthorityGitHub: "GitHub", fleetapi.AuthorityKarmax: "KARMAX"}[r.Authority] + "."
	}
	if r.Body != "" {
		s += "\n\n" + r.Body
	}
	hint := ""
	for _, c := range r.Choices {
		if c.Suggested {
			hint = "\n\nSuggested: " + c.Label
			if c.Why != "" {
				hint += " (" + c.Why + ")"
			}
		}
	}
	return cut(s, mostChatText-len(hint)) + hint
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// digest brings a person's updates to their chat in one message.
func (q *Requests) digest(ctx context.Context, of map[int64]ledger.Request, l []ledger.RequestPerson, all map[string]known, now time.Time) error {
	// What was tried before goes out again as it was: under its key, and with nothing new in it.
	key := l[0].ChatKey
	for _, p := range l {
		key = cmp.Or(p.ChatKey, key)
	}
	fresh := key == ""
	if fresh {
		key = fmt.Sprintf("digest:%s:%d", l[0].Login, l[0].Request)
	}
	l = slices.DeleteFunc(l, func(p ledger.RequestPerson) bool { return !fresh && p.ChatKey != key })
	text, n := "", 0
	for i := range l {
		r := of[l[i].Request]
		line := "- " + strings.ReplaceAll(cut(chatWords(r), 600), "\n\n", "\n  ")
		if strings.HasPrefix(r.Link, "https://") {
			line += "\n  " + r.Link
		}
		if n > 0 && len(text)+len(line) > mostChatText {
			break // the rest is the next message
		}
		text, n = text+"\n"+line, n+1
	}
	l = l[:n]
	var err error
	for i := range l {
		l[i].ChatKey = key
		l[i].Tries++
		if ok, e := q.db().SetChat(l[i], ledger.ChatWaits); e != nil || !ok {
			return errors.Join(err, e)
		}
	}
	err = q.Chat.Send(ctx, outbound.PersonMessage{Email: l[0].Email, Text: "What is new:" + text, Key: key})
	var out error
	for _, p := range l {
		switch {
		case errors.Is(err, outbound.ErrNoChat):
			out = errors.Join(out, q.stands(p, ledger.ChatDone, cut(err.Error(), 300)), q.noChat(of[p.Request], p, all, now))
		case err != nil:
			out = errors.Join(out, q.later(p, err, all, now))
		default:
			out = errors.Join(out, q.stands(p, ledger.ChatDone, ""))
		}
	}
	return out
}

// stands writes where a request stands in a chat. When it ended while it went out, the chat is to say so.
func (q *Requests) stands(p ledger.RequestPerson, chat, why string) error {
	was := p.Chat
	p.Chat, p.Error, p.Tries = chat, why, 0
	_, err := q.db().SetChat(p, was)
	return err
}

// later tries a chat again, in growing steps; what KARMAX holds is asked after every few minutes.
func (q *Requests) later(p ledger.RequestPerson, why error, all map[string]known, now time.Time) error {
	if p.Chat == ledger.ChatClosing {
		p.Tries++
	}
	was := p.Chat
	if p.Chat != ledger.ChatClosing || p.Error == "" {
		p.Error = cut(why.Error(), 300)
	}
	p.Due = now.Add(queuedAgain)
	if !errors.Is(why, outbound.ErrQueued) {
		p.Due = now.Add(min(time.Minute<<min(p.Tries, 5), 30*time.Minute))
	}
	if p.Tries > chatTries {
		p.Chat = ledger.ChatDone
	}
	_, err := q.db().SetChat(p, was)
	if p.Chat == ledger.ChatDone && was == ledger.ChatWaits && noAccess(all, p.Login) {
		err = errors.Join(err, q.db().RequestUnheard(p.Request))
	}
	if errors.Is(why, outbound.ErrQueued) {
		return err
	}
	return errors.Join(err, fmt.Errorf("request %d: the chat of %s: %w", p.Request, p.Login, why))
}

// noChat asks the next people now when somebody has neither a chat nor a phone here; whoever asked is told when they
// have no way into the fleet either.
func (q *Requests) noChat(r ledger.Request, p ledger.RequestPerson, all map[string]known, now time.Time) error {
	if noAccess(all, p.Login) {
		if err := q.db().RequestUnheard(r.ID); err != nil {
			return err
		}
	} else if l, err := q.db().NotifyDevices(p.Login); err != nil || len(l) > 0 {
		return err
	}
	if !waits(r.Kind) {
		return nil
	}
	return q.db().HurryRequest(r.ID, q.Clock.After(now, 0, r.Urgent))
}

// mayRead says a person may read a request now, on any device of theirs.
func (q *Requests) mayRead(ctx context.Context, r ledger.Request, login string, all map[string]known) (bool, error) {
	from, key, isExt := extKey(r.KeyOf())
	if ok, err := q.still(r, login, all); err != nil || !ok || !isExt {
		return ok, err
	}
	var bad error
	for _, c := range all[strings.ToLower(login)].as {
		ok, err := q.N.extShows(ctx, c, from, key)
		if ok {
			return true, nil
		}
		bad = errors.Join(bad, err)
	}
	return false, bad
}

// extShows asks an extension whether a caller may read what it told under a key.
func (n *Notifier) extShows(ctx context.Context, c *Caller, from, key string) (bool, error) {
	if !c.uses(from) {
		return false, nil
	}
	n.mu.Lock()
	reads := n.reads
	n.mu.Unlock()
	if reads == nil {
		return false, errNotLooked
	}
	l, err := reads(ctx, from, personAs(c), []string{key})
	return slices.Contains(l, key), err
}

// showsRequest says a caller may read a request in their inbox.
func (n *Notifier) showsRequest(ctx context.Context, c *Caller, id int64, all func() (map[string]known, error)) (bool, error) {
	n.mu.Lock()
	q := n.requests
	n.mu.Unlock()
	if q == nil {
		return false, nil
	}
	r, err := q.db().Request(id)
	if errors.Is(err, ledger.ErrNoRequest) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(r.People, func(p ledger.RequestPerson) bool { return strings.EqualFold(p.Login, c.Login) }) {
		return false, nil
	}
	l, err := all()
	if err != nil {
		return false, err
	}
	if ok, err := q.still(*r, c.Login, l); err != nil || !ok {
		return false, err
	}
	from, key, isExt := extKey(r.KeyOf())
	if !isExt {
		return true, nil
	}
	ok, err := n.extShows(ctx, c, from, key)
	if err != nil {
		err = errNotLooked
	}
	return ok, err
}

// SetRequests gives a notifier its requests, and fills in what its inboxes show of them.
func (n *Notifier) SetRequests(q *Requests) {
	n.mu.Lock()
	n.requests = q
	n.mu.Unlock()
	n.svc.Requests = func(login string, items []fleetapi.Notification, of []ledger.Notification) error {
		var ids []int64
		for i, x := range of {
			if ref, ok := strings.CutPrefix(x.Link, "/approvals/"); ok && x.Kind == fleetapi.NotifyApproval && ledger.RequestOf(x.Key) == 0 {
				items[i].RequestInfo = &fleetapi.RequestInfo{About: &fleetapi.RequestAbout{Type: "approval", Ref: ref}}
			}
			if id := ledger.RequestOf(x.Key); id != 0 {
				ids = append(ids, id)
			}
		}
		l, err := q.db().RequestsByID(ids)
		if err != nil || len(l) == 0 {
			return err
		}
		all, err := n.people()
		if err != nil {
			return err
		}
		for i, x := range of {
			if r, ok := l[ledger.RequestOf(x.Key)]; ok {
				info := q.info(r, all, login)
				items[i].Kind, items[i].RequestInfo = r.Kind, &info
			}
		}
		return nil
	}
}

// info is what an item says of a request to me, "" for who is nobody it was sent to.
func (q *Requests) info(r ledger.Request, all map[string]known, me string) fleetapi.RequestInfo {
	out := fleetapi.RequestInfo{Request: r.ID, Version: r.Version(), Urgent: r.Urgent, Authority: r.Authority, State: r.State}
	may := waits(r.Kind) && r.State == ledger.RequestOpen && (r.Authority == fleetapi.AuthorityFleet || saysAnswered(r)) && r.Deadline.After(q.now()) && me != "" && !strings.EqualFold(r.Asker, me)
	if may { // as answer has it
		asked, err := q.still(r, me, all)
		may = asked && err == nil
	}
	out.Answerable, out.Words = &may, ownWords(r)
	for _, c := range r.Choices {
		out.Choices = append(out.Choices, fleetapi.RequestChoice(c))
	}
	if saysAnswered(r) { // the others are chosen there
		out.Choices = []fleetapi.RequestChoice{{ID: answeredThere, Label: answeredLabel}}
	}
	if r.About != (ledger.RequestAbout{}) {
		a := fleetapi.RequestAbout(r.About)
		out.About = &a
	}
	if r.State == ledger.RequestAnswered {
		out.Answer = &fleetapi.RequestAnswer{Choice: r.Answer.Choice, Text: r.Answer.Words, By: fleetapi.Person{Login: r.Answer.By, Name: q.N.nameOf(r.Answer.By)}, Surface: r.Answer.Surface, At: r.Answer.At}
	}
	if r.State == ledger.RequestOpen && !r.Next.IsZero() {
		if _, name, _, err := q.after(r, all, r.Next); err == nil && name != "" {
			out.Next = &fleetapi.RequestNext{Who: name, At: r.Next}
		} else if err == nil {
			out.Next = &fleetapi.RequestNext{Who: "the operators", At: q.Clock.After(r.Created, q.Clock.Filled().OperatorsAfter, r.Urgent)}
		}
	}
	return out
}

// shown is a request as me sees it, "" for who is nobody it was sent to.
func (q *Requests) shown(r ledger.Request, all map[string]known, me string) (fleetapi.Request, error) {
	info := q.info(r, all, me)
	out := fleetapi.Request{Notification: fleetapi.Notification{Kind: r.Kind, Title: r.Title, Body: r.Body, Link: r.Link, At: r.Created, RequestInfo: &info},
		Project: r.Project, Asker: r.Asker, People: []fleetapi.RequestAsked{}, Created: r.Created, Deadline: r.Deadline, Holds: r.Holds}
	if r.State == ledger.RequestOpen && r.Next.IsZero() {
		out.Remind = r.Remind
	}
	if me != "" {
		id, at, read, err := q.db().RequestItem(r.ID, me)
		if err != nil {
			return out, err
		}
		if id != 0 {
			out.ID, out.At, out.Read = id, at, read
		}
	}
	for _, p := range r.People {
		x := fleetapi.RequestAsked{Person: fleetapi.Person{Login: p.Login, Name: cmp.Or(p.Name, q.N.nameOf(p.Login))}, Role: p.Role, At: p.At, Chat: p.Chat, Error: p.Error}
		if p.Error != "" && p.Chat == ledger.ChatDone {
			x.Chat = ""
		}
		out.People = append(out.People, x)
		out.Mine = out.Mine || me != "" && strings.EqualFold(p.Login, me)
	}
	return out, nil
}

// ExtRequest is an extension's Request: to those of its people who may use it, as NotifyChange has it.
func (q *Requests) ExtRequest(from string, x ext.Request) error {
	_, _, err := filed(func() (*ledger.Request, bool, error) { return nil, false, q.extRequest(from, x) })
	return err
}

func (q *Requests) extRequest(from string, x ext.Request) error {
	if x.Key == "" {
		return errors.New("a request needs a key")
	}
	in := fleetapi.RequestAdd{Project: x.Project, Topic: x.Topic, Kind: x.Kind, Title: x.Title, Body: x.Body, Link: x.Link, Authority: x.Authority, Deadline: x.Deadline, Urgent: x.Urgent, Except: x.Except}
	for _, c := range x.Choices {
		in.Choices = append(in.Choices, fleetapi.RequestChoice{ID: c.ID, Label: c.Label, NeedsReason: c.NeedsReason, Danger: c.Danger})
	}
	if x.About != (ext.About{}) {
		a := fleetapi.RequestAbout(x.About)
		in.About = &a
	}
	now := q.now()
	r, err := q.ready(in, "extension "+from, "x:"+from+":"+x.Key, now)
	if err != nil {
		return err
	}
	was, replaced, err := q.before(r)
	if err != nil {
		return err
	}
	var replaces int64
	if replaced {
		replaces = was.ID
	} else if was != nil {
		return nil
	}
	all, err := q.N.people()
	if err != nil {
		return err
	}
	var people []ledger.RequestPerson
	for _, login := range x.To {
		login = strings.ToLower(login)
		if k := all[login]; usesExt(all, login, from) && !excepted(r, login, k.Email) {
			people = append(people, ledger.RequestPerson{Login: login, Email: cmp.Or(k.Email, login), Name: k.Name})
		}
	}
	if x.Project != "" {
		p, err := q.db().ProjectPeople(x.Project)
		if err != nil {
			return fmt.Errorf("project %s: %w", x.Project, err)
		}
		r.Role = strings.ToLower(notify.Line(x.Role))
		for i := range people { // a contact who was named is asked as one: no contact any more, not asked any more
			if j := slices.IndexFunc(p.Contacts, func(c ledger.Contact) bool { return c.ID() == people[i].Login }); j >= 0 {
				people[i].Role = p.Contacts[j].Role
			}
		}
		if len(people) == 0 {
			for _, c := range lineOf(p.Contacts, r.Role, r.Topic, r.Kind) {
				if x := askedAs(c, all); usesExt(all, c.ID(), from) && !excepted(r, x.Login, x.Email) {
					people = append(people, x)
					break
				}
			}
		}
		if len(people) == 0 { // nobody of the project is left
			people = slices.DeleteFunc(askable(r, q.operators(all)), func(p ledger.RequestPerson) bool { return !usesExt(all, p.Login, from) })
		}
	}
	if len(people) == 0 {
		return fmt.Errorf("%w: nobody of these uses this extension, and no operator does", ext.ErrNobodyAsked)
	}
	_, _, err = q.file(r, replaces, people, all, now)
	return err
}

// ExtSettle is an extension's Settle.
func (q *Requests) ExtSettle(from, key string, a ext.Answer) error {
	if key == "" {
		return errors.New("settle needs a key")
	}
	key = "x:" + from + ":" + key
	told, err := q.db().HasNotification(key) // a notice's
	if err != nil {
		return err
	}
	err = q.N.svc.Settle(key)
	r, e := q.db().RequestByKey(key)
	if errors.Is(e, ledger.ErrNoRequest) {
		if err == nil && !told {
			err = fmt.Errorf("%w: nothing was told under it", ext.ErrUnknownKey)
		}
		return err
	} else if e != nil {
		return errors.Join(err, e)
	}
	state := ledger.RequestAnswered
	if a.Withdrawn {
		state = ledger.RequestWithdrawn
	}
	one := func(s string) string { return cut(notify.Line(s), 200) }
	_, e = q.db().CloseRequest(r.ID, state, ledger.RequestAnswer{Choice: one(a.Choice), Words: cut(notify.Text(q.clean(a.Text)), maxAnswer),
		By: one(a.By), Surface: one(a.Surface)}, false, q.now())
	return errors.Join(err, e)
}

// ExtWaits is an extension's Waits.
func (q *Requests) ExtWaits(from, key string) error {
	r, err := q.db().RequestByKey("x:" + from + ":" + key)
	if errors.Is(err, ledger.ErrNoRequest) {
		return fmt.Errorf("%w: nothing was asked under it", ext.ErrUnknownKey)
	} else if err != nil {
		return err
	}
	switch {
	case r.State == ledger.RequestExpired:
		return fmt.Errorf("%w: nobody answered in time", ext.ErrExpired)
	case r.State != ledger.RequestOpen || !r.Next.IsZero():
		return nil
	}
	all, err := q.N.people()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(r.People, func(p ledger.RequestPerson) bool { return q.isOperator(all, p.Login) && usesExt(all, p.Login, from) }) {
		return fmt.Errorf("%w: no operator was asked, and nobody more is", ext.ErrNobodyLeft)
	}
	return nil
}

var surfaceOK = regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}$`)

// surfaceOf is where a request to fleetd says it comes from.
func surfaceOf(r *http.Request, said string) (string, error) {
	switch {
	case said == "" && wayOf(r) == who.CLI:
		return fleetapi.SurfaceCLI, nil
	case said == "":
		return fleetapi.SurfaceApp, nil
	case said == fleetapi.SurfaceChat || said == fleetapi.SurfaceGitHub:
		return "", badRequest{fmt.Errorf("surface %s: no client is that", said)}
	case !surfaceOK.MatchString(said):
		return "", badRequest{errors.New("surface: want a word of at most 20 small letters, digits and dashes, like app")}
	}
	return said, nil
}

// requestConflict is a 409 with the request as it is now.
type requestConflict struct{ with fleetapi.RequestConflict }

func (c requestConflict) Error() string { return c.with.Error }

func requestRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	of := func() (*Requests, error) {
		if n := notifierOf(ops); n != nil {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.requests != nil {
				return n.requests, nil
			}
		}
		return nil, notFound{errors.New("this fleetd asks people nothing (it needs tailnet: in fleet.yaml)")}
	}
	one := func(r *http.Request) (*Requests, *ledger.Request, error) {
		q, err := of()
		if err != nil {
			return nil, nil, err
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return nil, nil, badRequest{fmt.Errorf("request %q: want its number", r.PathValue("id"))}
		}
		x, err := q.db().Request(id)
		return q, x, noRequest(err)
	}
	answered := func(q *Requests, x *ledger.Request, me string) (any, error) {
		all, err := q.N.people()
		if err != nil {
			return nil, err
		}
		return q.shown(*x, all, me)
	}
	loginOf := func(r *http.Request) string {
		if c := callerOf(r); c != nil {
			return strings.ToLower(c.Login)
		}
		return ""
	}
	// mine says a request is the caller's to read: a person's when they are asked, a lead's when it is its project's, and
	// a token's of the operator's side.
	mine := func(r *http.Request, q *Requests, x *ledger.Request) (bool, error) {
		if lead, is := leadOf(r); is {
			_, _, isExt := extKey(x.KeyOf()) // who reads an extension's is the extension's to say
			return x.Project == lead && !isExt, nil
		}
		if c := callerOf(r); c != nil && c.Login != "" {
			return q.N.showsRequest(r.Context(), c, x.ID, q.N.people)
		}
		s := scopeOf(r)
		return s == full || s == console, nil
	}

	route("GET "+fleetapi.PathRequests, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		q, err := of()
		if err != nil {
			return nil, err
		}
		state, project := r.URL.Query().Get("state"), r.URL.Query().Get("project")
		if lead, is := leadOf(r); is {
			project = lead
		}
		if !slices.Contains([]string{"", ledger.RequestOpen, ledger.RequestsClosed}, state) {
			return nil, badRequest{fmt.Errorf("state %q: want open or closed", state)}
		}
		me := loginOf(r)
		all, err := q.N.people()
		if err != nil {
			return nil, err
		}
		out := fleetapi.RequestList{Items: []fleetapi.Request{}}
		for below := int64(0); ; { // as many as it takes: some are not the caller's to read
			l, err := q.db().Requests(state, project, me, below, mostRequests)
			if err != nil {
				return nil, err
			}
			for i := range l {
				below = l[i].ID
				ok, err := mine(r, q, &l[i])
				if err != nil && !errors.Is(err, errNotLooked) {
					return nil, err
				}
				if !ok {
					continue
				}
				x, err := q.shown(l[i], all, me)
				if err != nil {
					return nil, err
				}
				if out.Items = append(out.Items, x); len(out.Items) == mostRequests {
					return out, nil
				}
			}
			if len(l) < mostRequests {
				return out, nil
			}
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
		}
	}, full, console, guest, member)

	route("GET "+fleetapi.PathRequest+"{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		q, x, err := one(r)
		if err != nil {
			return nil, err
		}
		if ok, err := mine(r, q, x); errors.Is(err, errNotLooked) {
			return nil, unavailable{err}
		} else if err != nil {
			return nil, err
		} else if !ok { // never say which requests there are
			return nil, notFound{ledger.ErrNoRequest}
		}
		return answered(q, x, loginOf(r))
	}, full, console, guest, member)

	route("POST "+fleetapi.PathRequests, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var in fleetapi.RequestAdd
		if err := body(r, &in); err != nil {
			return nil, err
		}
		asker := cut(notify.Line(in.From), 200)
		if lead, is := leadOf(r); is {
			if in.Project != "" && in.Project != lead {
				return nil, forbidden{fmt.Errorf("this is the lead of %s: it asks for its own project only", lead)}
			}
			in.Project = lead
			asLead(r, &asker)
		} else if me := loginOf(r); me != "" {
			asker = me
		} else if isOperator(r) || asker == "" {
			asker = ledger.Operator
		}
		toAdmins := in.Kind == fleetapi.RequestFleet && noOrchestrator(ops)
		if toAdmins {
			if to := strings.ToLower(strings.TrimSpace(in.To)); to != "" && to != operatorRole {
				return nil, badRequest{fmt.Errorf("a request of the kind %s goes to the admins: it names nobody", in.Kind)}
			}
			in.Kind, in.To = fleetapi.RequestBlocked, operatorRole
		} else if in.Kind == fleetapi.RequestFleet {
			return askOfFleet(r.Context(), ops, in, asker)
		}
		q, err := of()
		if err != nil {
			return nil, err
		}
		filled := ""
		if _, is := leadOf(r); is && !toAdmins && strings.TrimSpace(in.Topic) == "" {
			// A lead that names no topic asks about its project's code: those who are asked about the repo come
			// first, before the operators. An explicit topic always wins; a project without a repo stays as it was.
			p, err := q.db().Project(in.Project)
			if err != nil && !errors.Is(err, ledger.ErrNoProject) {
				return nil, err
			}
			if err == nil && strings.TrimSpace(p.Repo) != "" {
				people, err := q.db().ProjectPeople(in.Project)
				if err != nil {
					return nil, err
				}
				role := strings.ToLower(strings.TrimSpace(in.To))
				if slices.ContainsFunc(people.Contacts, func(c ledger.Contact) bool { return c.Role == role }) { // a role, not a person
					filled = repoTopic + strings.TrimSpace(p.Repo)
					in.Topic = filled
				}
			}
		}
		x, added, err := q.Add(in, asker)
		if err != nil {
			return nil, err
		}
		all, err := q.N.people()
		if err != nil {
			return nil, err
		}
		out, err := q.shown(*x, all, loginOf(r))
		if err != nil {
			return nil, err
		}
		out.Existing = !added
		if filled != "" && added { // a request asked before keeps the topic it had
			out.Note = fmt.Sprintf("no --topic: it is about %s, the project's repo, so who is asked about it comes first (--topic says otherwise)", filled)
		}
		if toAdmins {
			out.Note = "this fleet has no orchestrator: it is a request to the admins, and their answer comes to you as a message"
			if len(q.Clock.Operators) > 0 {
				out.Note = "this fleet has no orchestrator: it is a request to the operators, and their answer comes to you as a message"
			}
		}
		return out, nil
	}, fullOnly...)

	route("POST "+fleetapi.PathRequest+"{id}/answer", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		q, x, err := one(r)
		if err != nil {
			return nil, err
		}
		var in fleetapi.RequestReply
		if err := body(r, &in); err != nil {
			return nil, err
		}
		me := loginOf(r)
		if _, is := leadOf(r); is || me == "" {
			return nil, forbidden{errors.New("a person answers, from their own device: not a token")}
		}
		if ok, err := mine(r, q, x); errors.Is(err, errNotLooked) {
			return nil, unavailable{err}
		} else if err != nil {
			return nil, err
		} else if !ok {
			if c := callerOf(r); len(q.Clock.Operators) > 0 && ofAdmin(c) && !q.Clock.Names(c.Login, "") && ofOperators(*x) {
				return nil, forbidden{errors.New("this is asked of the operators, and requests.operators in fleet.yaml does not name you: only those it names answer it")}
			}
			return nil, forbidden{errors.New("you are not asked this")}
		}
		surface, err := surfaceOf(r, in.Surface)
		if err != nil {
			return nil, err
		}
		id := x.ID
		x, err = q.answer(id, me, surface, in.Choice, in.Text, in.Version)
		var c conflict
		if errors.As(err, &c) {
			now, e := q.db().Request(id)
			if e != nil {
				return nil, noRequest(e)
			}
			all, e := q.N.people()
			if e != nil {
				return nil, e
			}
			item, e := q.shown(*now, all, me)
			if e != nil {
				return nil, e
			}
			return nil, requestConflict{fleetapi.RequestConflict{Error: err.Error(), Item: item}}
		} else if err != nil {
			return nil, err
		}
		return answered(q, x, me)
	}, full, guest, member)

	route("POST "+fleetapi.PathRequest+"{id}/withdraw", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		q, x, err := one(r)
		if err != nil {
			return nil, err
		}
		lead, is := leadOf(r)
		if is && x.Asker != "lead-"+lead {
			return nil, notFound{ledger.ErrNoRequest}
		}
		ok, err := q.db().CloseRequest(x.ID, ledger.RequestWithdrawn, ledger.RequestAnswer{}, !is && waits(x.Kind), q.now()) // a lead knows that it did
		if err != nil {
			return nil, err
		}
		if x, err = q.db().Request(x.ID); err != nil {
			return nil, noRequest(err)
		}
		if !ok && x.State != ledger.RequestWithdrawn {
			return nil, conflict{errors.New(howEnded(*x, q.N.nameOf))}
		}
		return answered(q, x, loginOf(r))
	}, fullOnly...)

	route("POST "+fleetapi.PathRequest+"{id}/change", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		q, x, err := one(r)
		if err != nil {
			return nil, err
		}
		if lead, is := leadOf(r); is && x.Asker != "lead-"+lead {
			return nil, notFound{ledger.ErrNoRequest}
		}
		var in fleetapi.RequestChange
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.To == "" && in.Title == "" && in.Body == "" && len(in.Holds) == 0 {
			return nil, badRequest{errors.New("say what is another now: to, title, body or holds")}
		}
		if x.State != ledger.RequestOpen {
			return nil, conflict{errors.New(howEnded(*x, q.N.nameOf))}
		}
		if x, err = q.Change(*x, in); err != nil {
			return nil, err
		}
		return answered(q, x, loginOf(r))
	}, fullOnly...)

	limit := newCallbackLimit()
	route("POST "+fleetapi.PathRequest+"{id}/chat", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		cb, err := opsAs[ApprovalCallbacks](ops)
		if err != nil {
			return nil, err
		}
		if l := listenerOf(r); l == "" || l != cb.CallbackListen() {
			return nil, notFound{errors.New("no answers from chats on this listener")}
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return nil, badRequest{fmt.Errorf("request %q: want its number", r.PathValue("id"))}
		}
		if !limit.allow(id, clientIP(r), time.Now()) {
			return nil, tooMany{fmt.Errorf("too many answers for request %d; try again in a minute", id)}
		}
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			return nil, unauthorized{errors.New("the message's callback token is required")}
		}
		var in fleetapi.RequestReply
		if err := body(r, &in); err != nil {
			return nil, err
		}
		q, x, err := one(r)
		var gone notFound
		if err != nil && !errors.As(err, &gone) {
			return nil, err
		}
		wrong := forbidden{errors.New("not a token of this request")} // never say which requests there are
		if err != nil {
			return nil, wrong
		}
		i := slices.IndexFunc(x.People, func(p ledger.RequestPerson) bool {
			return p.Token != "" && subtle.ConstantTimeCompare([]byte(p.Token), []byte(token)) == 1
		})
		if i < 0 {
			return nil, wrong
		}
		login := x.People[i].Login
		if id, ok := strings.CutPrefix(in.Choice, answeredThere+":"); ok { // of a reminder, which has several
			n, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				return nil, badRequest{fmt.Errorf("choice %q", cut(in.Choice, 60))}
			}
			y, err := q.db().Request(n)
			if err != nil || !slices.ContainsFunc(y.People, func(p ledger.RequestPerson) bool { return p.Login == login }) {
				return nil, wrong
			}
			x, in.Choice = y, answeredThere
		}
		if x.State == ledger.RequestOpen {
			all, err := q.N.people()
			if err != nil {
				return nil, err
			}
			ok, err := q.mayRead(r.Context(), *x, login, all)
			if err != nil {
				return nil, unavailable{err}
			}
			if !ok {
				return nil, forbidden{errors.New("they are not asked any more")}
			}
		}
		if _, err := q.answer(x.ID, login, fleetapi.SurfaceChat, in.Choice, in.Text, ""); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	}, callback)

	route("PUT "+fleetapi.PathProject+"{id}/contacts", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[RequestAskers](ops)
		if err != nil {
			return nil, err
		}
		var in []fleetapi.Contact
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return p.SetContacts(r.PathValue("id"), in, time.Now())
	}, fullOnly...)
}
