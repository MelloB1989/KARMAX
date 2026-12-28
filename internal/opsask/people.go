package opsask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// People asks and tells one person at a time, by address, in their one-to-one
// chat. The asker (fleetd) keeps the request and is the owner of its truth:
// this is the leg to the person and back. A message is stored before it is
// posted and posted until it is there; only the user Google names for the
// address, writing in that one-to-one chat, answers it, by its code or by
// quoting it; the first answer is stored before it is handed to the asker, and
// handed over until the asker has said what it makes of it.
type People struct {
	repo PeopleRepo
	chat DirectChat
	cfg  PeopleConfig
	log  *zap.Logger
	kick chan struct{}

	mu sync.Mutex
	// unread is since when a chat could not be read, in this process.
	unread map[string]time.Time
}

// ErrNoChat is a person with no one-to-one chat, and none that can be opened.
var ErrNoChat = errors.New("no one-to-one chat with this person")

// ErrKeyTaken is a key already used for somebody else.
var ErrKeyTaken = errors.New("this key belongs to a message to another address")

// DirectChat is the chat platform, as one account.
type DirectChat interface {
	// Find names the one-to-one chat with an address and the user it is there;
	// ErrNoChat when there is none.
	Find(ctx context.Context, email string) (space, user string, err error)
	// Post writes text; the same requestID again is the same message.
	Post(ctx context.Context, space, thread, text, requestID string) (threadID, messageID string, err error)
	// Messages lists what was written after a moment, oldest first.
	Messages(ctx context.Context, space string, after time.Time, max int) ([]gchat.Message, error)
}

// PeopleRepo is where the messages live; *store.Store is one.
type PeopleRepo interface {
	CreatePeopleAsk(a store.PeopleAsk) error
	PeopleAskByKey(key string) (store.PeopleAsk, error)
	LivePeopleAsks(closedSince time.Time) ([]store.PeopleAsk, error)
	TryPeopleAsk(id string, tries int, next time.Time) (bool, error)
	PeopleAskFound(id, space, user string) error
	PeopleAskPosted(id, space, user, thread, message string) error
	PeopleAskNotPosted(id, state, reason string) error
	RequeuePeopleAsk(id string, now time.Time) error
	ReadPeopleAsk(id string, at time.Time) error
	AnswerPeopleAsk(id, message, choice, answer string, at, now time.Time) (bool, error)
	NotePeopleAsk(id, message, note string, at, now time.Time) error
	PeopleMessageIsAsks(message string) (bool, error)
	GivePeopleMessage(space, message string, now time.Time) (bool, error)
	PeopleAskNoteTold(id string, seq int) error
	RetryPeopleAnswer(id string, next time.Time) error
	SettlePeopleAnswer(id, state, note string) error
	ClosePeopleAsk(key, text string, at time.Time) (bool, error)
	PeopleAskCloseTold(id string) error
}

// PeopleConfig tunes People. Zero values take the defaults noted.
type PeopleConfig struct {
	// CallbackHosts are the hosts an answer may go to besides loopback.
	CallbackHosts []string
	// Tick is how often answers are read and what failed is tried again (20s).
	Tick time.Duration
	// Wait is how long Send waits for the message to be posted (8s).
	Wait time.Duration
	// CallTimeout bounds one call to the chat platform (60s).
	CallTimeout time.Duration
	Now         func() time.Time
	HTTP        *http.Client
}

// Choice is one answer a person may give.
type Choice struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	NeedsReason bool   `json:"needs_reason"`
}

// PersonMessage is what is sent to one person.
type PersonMessage struct {
	Email   string   `json:"email"`
	Text    string   `json:"text"`
	Link    string   `json:"link"`
	Choices []Choice `json:"choices"`
	// Reply asks for an answer in the person's own words when there are no choices.
	Reply bool `json:"reply"`
	// Harmless says the answer can be taken back: then a bare choice word
	// written right after the message gives it. Otherwise it needs the code.
	Harmless bool `json:"harmless"`
	// Key is the message's own: the same key is never sent twice.
	Key           string `json:"key"`
	Request       string `json:"request"`
	CallbackURL   string `json:"callback_url"`
	CallbackToken string `json:"callback_token"`
}

// PersonStatus is where a message stands: queued, sent, no_chat or closed.
type PersonStatus struct {
	ID    string `json:"id,omitempty"`
	Code  string `json:"code,omitempty"`
	Key   string `json:"key"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

const (
	stateClosed  = "closed"
	stateUnknown = "unknown"
	// maxPersonText keeps a message under Google Chat's limit.
	maxPersonText = 3500
	maxNote       = 500
	readPage      = 100
	// clockSkew is how far this clock may run ahead of the platform's.
	clockSkew = 2 * time.Minute
)

// NewPeople builds the service; Run does its work.
func NewPeople(repo PeopleRepo, chat DirectChat, cfg PeopleConfig, log *zap.Logger) *People {
	if cfg.Tick <= 0 {
		cfg.Tick = 20 * time.Second
	}
	if cfg.Wait <= 0 {
		cfg.Wait = 8 * time.Second
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 10 * time.Second}
	}
	// The token goes where it was allowed to, never where a redirect points.
	hc := *cfg.HTTP
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.HTTP = &hc
	if log == nil {
		log = zap.NewNop()
	}
	return &People{repo: repo, chat: chat, cfg: cfg, log: log, kick: make(chan struct{}, 1), unread: map[string]time.Time{}}
}

// Send stores a message to a person and waits a moment for it to be posted.
// The same key again sends nothing and says where the first one stands; one
// whose person had no chat is tried afresh.
func (p *People) Send(ctx context.Context, in PersonMessage) (PersonStatus, error) {
	in.Email, in.Key = strings.ToLower(strings.TrimSpace(in.Email)), strings.TrimSpace(in.Key)
	in.Text, in.Link = strings.TrimSpace(in.Text), strings.TrimSpace(in.Link)
	at := strings.Index(in.Email, "@")
	switch {
	case at < 1 || at == len(in.Email)-1 || strings.ContainsAny(in.Email, " \t\r\n/?#<>,;") || strings.Count(in.Email, "@") != 1:
		return PersonStatus{}, fmt.Errorf("%w: email must be one address", ErrInvalid)
	case in.Key == "" || len(in.Key) > 255:
		return PersonStatus{}, fmt.Errorf("%w: a key of at most 255 bytes is required", ErrInvalid)
	case in.Text == "":
		return PersonStatus{}, fmt.Errorf("%w: a text is required", ErrInvalid)
	}
	seen := map[string]bool{}
	for i, c := range in.Choices {
		c.ID, c.Label = strings.TrimSpace(c.ID), strings.Join(strings.Fields(c.Label), " ")
		if c.Label == "" {
			c.Label = c.ID
		}
		if c.ID == "" || seen[fold(c.ID)] {
			return PersonStatus{}, fmt.Errorf("%w: every choice needs an id of its own", ErrInvalid)
		}
		seen[fold(c.ID)] = true
		in.Choices[i] = c
	}
	for i, c := range in.Choices {
		for j, o := range in.Choices {
			if i != j && (fold(c.Label) == fold(o.Label) || fold(c.Label) == fold(o.ID)) {
				return PersonStatus{}, fmt.Errorf("%w: two choices read the same: %s", ErrInvalid, c.Label)
			}
		}
	}
	if len(in.Choices) > 0 || in.Reply {
		u, err := url.Parse(in.CallbackURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return PersonStatus{}, fmt.Errorf("%w: callback_url must be an http(s) URL", ErrInvalid)
		}
		if !callbackAllowed(u, p.cfg.CallbackHosts) {
			return PersonStatus{}, fmt.Errorf("%w: callback_url host %s is not allowed", ErrInvalid, u.Host)
		}
	}

	a, err := p.repo.PeopleAskByKey(in.Key)
	if errors.Is(err, sql.ErrNoRows) {
		a, err = p.create(in)
	}
	if err != nil {
		return PersonStatus{}, fmt.Errorf("store message: %w", err)
	}
	if a.Email != in.Email {
		return PersonStatus{Key: in.Key}, ErrKeyTaken
	}
	if a.State == store.PeopleAskNoChat && a.ClosedAt == nil {
		if err := p.repo.RequeuePeopleAsk(a.ID, p.cfg.Now()); err != nil {
			return PersonStatus{}, err
		}
		a.State = store.PeopleAskQueued
	}
	if a.State != store.PeopleAskQueued || a.ClosedAt != nil {
		return statusOf(a), nil
	}
	p.wakeUp()
	deadline := time.Now().Add(p.cfg.Wait)
	for {
		if a, err = p.repo.PeopleAskByKey(in.Key); err != nil {
			return PersonStatus{}, err
		}
		settled := a.State != store.PeopleAskQueued || a.ClosedAt != nil || a.Error != ""
		if settled || !time.Now().Before(deadline) {
			return statusOf(a), nil
		}
		select {
		case <-ctx.Done():
			return statusOf(a), nil // stored: it goes out all the same
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (p *People) create(in PersonMessage) (store.PeopleAsk, error) {
	now := p.cfg.Now()
	if in.Choices == nil {
		in.Choices = []Choice{}
	}
	choices, _ := json.Marshal(in.Choices)
	a := store.PeopleAsk{
		ID: uuid.New().String(), Key: in.Key, Email: in.Email, Request: in.Request,
		ChoicesJSON: string(choices), WantsReply: in.Reply, Harmless: in.Harmless, CallbackURL: in.CallbackURL, CallbackToken: in.CallbackToken,
		CreatedAt: now, ReadTo: now.Add(-clockSkew),
	}
	for attempt := 0; ; attempt++ {
		a.Code = newCode()
		a.Text = personText(in, a.Code)
		err := p.repo.CreatePeopleAsk(a)
		if errors.Is(err, store.ErrPeopleAskCode) && attempt < 10 {
			continue
		}
		if err != nil && !errors.Is(err, store.ErrPeopleAskKey) {
			return a, err
		}
		return p.repo.PeopleAskByKey(in.Key)
	}
}

// Close settles a message that was answered elsewhere, or is no longer wanted:
// text is the line the person gets. One not posted yet never is.
func (p *People) Close(key, text string) (PersonStatus, error) {
	key = strings.TrimSpace(key)
	a, err := p.repo.PeopleAskByKey(key)
	if errors.Is(err, sql.ErrNoRows) {
		return PersonStatus{Key: key, State: stateUnknown}, nil
	}
	if err != nil {
		return PersonStatus{}, err
	}
	text = clip(strings.TrimSpace(text), maxNote)
	if text == "" {
		text = "Closed."
	}
	if _, err := p.repo.ClosePeopleAsk(key, text, p.cfg.Now()); err != nil {
		return PersonStatus{}, err
	}
	p.wakeUp()
	return PersonStatus{ID: a.ID, Code: a.Code, Key: key, State: stateClosed}, nil
}

func statusOf(a store.PeopleAsk) PersonStatus {
	st := PersonStatus{ID: a.ID, Code: a.Code, Key: a.Key, State: a.State, Error: a.Error}
	if a.ClosedAt != nil {
		st.State = stateClosed
	}
	return st
}

func (p *People) wakeUp() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// Run posts, reads and hands over until ctx ends. It is the only one that
// calls the chat platform, so one message is never worked on twice at once.
func (p *People) Run(ctx context.Context) {
	t := time.NewTicker(p.cfg.Tick)
	defer t.Stop()
	p.Sweep(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.kick:
			p.deliver(ctx)
		case <-t.C:
			p.Sweep(ctx)
		}
	}
}

// Sweep does one round: what is owed goes out, answers are read, and what they
// lead to goes out.
func (p *People) Sweep(ctx context.Context) {
	p.deliver(ctx)
	p.read(ctx)
	p.deliver(ctx)
}

func (p *People) live() []store.PeopleAsk {
	rows, err := p.repo.LivePeopleAsks(p.cfg.Now().Add(-recentlyClosed))
	if err != nil {
		p.log.Warn("messages to people not read from the store", zap.Error(err))
	}
	return rows
}

// deliver posts what is queued, hands answers over and writes the lines owed.
func (p *People) deliver(ctx context.Context) {
	for _, a := range p.live() {
		if ctx.Err() != nil {
			return
		}
		now := p.cfg.Now()
		if a.State == store.PeopleAskQueued && a.ClosedAt == nil && !now.Before(a.NextAt) {
			p.post(ctx, a, now)
		}
		if a.AnswerState == store.PeopleAnswerPending && !now.Before(a.AnswerNextAt) {
			p.handOver(ctx, a, now)
		}
	}
	for _, a := range p.live() { // again: what was just settled owes its line now
		if ctx.Err() != nil {
			return
		}
		if a.Message == "" {
			continue
		}
		if a.Note != "" && p.line(ctx, a, a.Note, fmt.Sprintf("note-%d", a.NoteSeq)) {
			p.stored(a, p.repo.PeopleAskNoteTold(a.ID, a.NoteSeq))
		}
		if a.ClosedAt != nil && !a.CloseTold && p.line(ctx, a, a.CloseText, "close") {
			p.stored(a, p.repo.PeopleAskCloseTold(a.ID))
		}
	}
}

func (p *People) post(ctx context.Context, a store.PeopleAsk, now time.Time) {
	won, err := p.repo.TryPeopleAsk(a.ID, a.Tries, now.Add(backoff(a.Tries)))
	if err != nil || !won {
		p.stored(a, err)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, p.cfg.CallTimeout)
	defer cancel()
	space, user, err := p.chat.Find(cctx, a.Email)
	if err == nil && (space == "" || user == "") {
		err = errors.New("the chat platform did not say who the person is")
	}
	if err == nil {
		err = p.repo.PeopleAskFound(a.ID, space, user)
	}
	var thread, message string
	if err == nil && a.Tries > 0 {
		// An earlier try may have been posted with its outcome lost.
		thread, message, err = p.posted(cctx, a, space, user)
	}
	if err == nil && message == "" {
		thread, message, err = p.chat.Post(comms.WithSendKey(cctx, "people:"+a.ID), space, thread, a.Text, a.ID)
		if err == nil && message == "" {
			err = errors.New("the chat platform did not name the message")
		}
	}
	if err != nil {
		state := store.PeopleAskQueued
		if errors.Is(err, ErrNoChat) {
			state = store.PeopleAskNoChat
		}
		p.log.Warn("message to a person not posted", zap.String("ask", a.Code), zap.Int("try", a.Tries+1), zap.Error(err))
		p.stored(a, p.repo.PeopleAskNotPosted(a.ID, state, clip(err.Error(), maxNote)))
		return
	}
	p.stored(a, p.repo.PeopleAskPosted(a.ID, space, user, thread, message))
	p.log.Info("message to a person posted", zap.String("ask", a.Code), zap.String("request", a.Request))
}

// posted looks for the message in the chat by its code: written by this side,
// since the only other one there is the person.
func (p *People) posted(ctx context.Context, a store.PeopleAsk, space, user string) (thread, message string, err error) {
	for after := a.CreatedAt.Add(-clockSkew); ; {
		ms, err := p.chat.Messages(ctx, space, after, readPage)
		if err != nil {
			return "", "", err
		}
		for _, m := range ms {
			if m.Sender != "" && m.Sender != user && strings.Contains(m.Text, a.Code) {
				return m.Thread, m.Name, nil
			}
		}
		if len(ms) < readPage || !ms[len(ms)-1].Created.After(after) {
			return "", "", nil
		}
		after = ms[len(ms)-1].Created
	}
}

// line writes one line about a message, once: its request ID is made from what
// it is, so a line repeated after a crash is the same message.
func (p *People) line(ctx context.Context, a store.PeopleAsk, text, what string) bool {
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(a.ID+":"+what)).String()
	cctx, cancel := context.WithTimeout(ctx, p.cfg.CallTimeout)
	defer cancel()
	_, _, err := p.chat.Post(comms.WithSendKey(cctx, "people:"+id), a.Space, a.Thread, a.Code+": "+text, id)
	if err != nil && !errors.Is(err, comms.ErrDuplicateSend) {
		p.log.Warn("line to a person not posted; tried again", zap.String("ask", a.Code), zap.Error(err))
		return false
	}
	return true
}

// read takes the new messages of every chat with an ask a person may answer.
func (p *People) read(ctx context.Context) {
	chats := map[string][]store.PeopleAsk{}
	var order []string
	for _, a := range p.live() {
		if a.Message == "" || !answerable(a) {
			continue
		}
		if _, ok := chats[a.Space]; !ok {
			order = append(order, a.Space)
		}
		chats[a.Space] = append(chats[a.Space], a)
	}
	for _, space := range order {
		if ctx.Err() != nil {
			return
		}
		asks := chats[space]
		after := asks[0].ReadTo
		for _, a := range asks {
			if a.ReadTo.Before(after) {
				after = a.ReadTo
			}
		}
		cctx, cancel := context.WithTimeout(ctx, p.cfg.CallTimeout)
		ms, err := p.chat.Messages(cctx, space, after, readPage)
		if err == nil {
			err = p.take(cctx, asks, ms)
		}
		cancel()
		p.noteRead(space, err)
		if err != nil {
			p.log.Warn("a person's chat could not be read; tried again", zap.Error(err))
		}
	}
}

func answerable(a store.PeopleAsk) bool { return a.WantsReply || len(choicesOf(a)) > 0 }

func (p *People) noteRead(space string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		delete(p.unread, space)
	} else if _, ok := p.unread[space]; !ok {
		p.unread[space] = p.cfg.Now()
	}
}

const (
	// unreadLimit is how long a chat that cannot be read here holds its
	// messages back from the agents, and sureTries how many tries to post one
	// whose outcome is unknown do.
	unreadLimit = 10 * time.Minute
	sureTries   = 4
)

// Claim says whose a chat message is: an ask's, or the agents' who read the
// account's chats (gchat.Claim). In a chat with an ask to answer it waits until
// that ask has read as far as the message, so each has exactly one owner, also
// over a restart. A chat that cannot be read here is let go after a while: then
// the agents get what the person wrote rather than nobody.
func (p *People) Claim(m gchat.Message) (gchat.Verdict, error) {
	if asks, err := p.repo.PeopleMessageIsAsks(m.Name); err != nil {
		return gchat.Wait, err
	} else if asks {
		return gchat.Skip, nil
	}
	now := p.cfg.Now()
	live, err := p.repo.LivePeopleAsks(now.Add(-recentlyClosed))
	if err != nil {
		return gchat.Wait, err
	}
	p.mu.Lock()
	since, failing := p.unread[m.Space]
	p.mu.Unlock()
	if !failing || now.Sub(since) < unreadLimit {
		for _, a := range live {
			if a.Space != m.Space || !answerable(a) || !m.Created.After(a.ReadTo) {
				continue
			}
			if a.Message != "" || a.ClosedAt == nil && a.State == store.PeopleAskQueued && a.Tries <= sureTries {
				return gchat.Wait, nil
			}
		}
	}
	given, err := p.repo.GivePeopleMessage(m.Space, m.Name, now)
	switch {
	case err != nil:
		return gchat.Wait, err
	case !given:
		return gchat.Skip, nil
	}
	return gchat.Publish, nil
}

// take gives each message to the ask it answers, and moves the reading on only
// once that is written down: after an error it is read again from there.
func (p *People) take(ctx context.Context, asks []store.PeopleAsk, ms []gchat.Message) error {
	for _, m := range ms {
		i, rest, ok := answered(asks, m)
		if ok && !m.Created.After(asks[i].ReadTo) {
			continue
		}
		var err error
		if ok {
			err = p.answer(asks[i], rest, m)
		} else if i, ok = bare(asks, m); ok {
			ok, err = p.bareAnswer(ctx, asks[i], m)
		}
		if errors.Is(err, store.ErrPeopleMessageTaken) {
			continue
		}
		if err != nil {
			return err
		}
		if ok {
			if asks[i], err = p.repo.PeopleAskByKey(asks[i].Key); err != nil {
				return err
			}
		}
	}
	if len(ms) == 0 {
		return nil
	}
	last := ms[len(ms)-1].Created
	for _, a := range asks {
		if last.After(a.ReadTo) {
			if err := p.repo.ReadPeopleAsk(a.ID, last); err != nil {
				return err
			}
		}
	}
	return nil
}

// bare finds the ask a message may mean that names none: it is nothing but one
// of the choices, and only one ask in the chat is open to this person.
func bare(asks []store.PeopleAsk, m gchat.Message) (int, bool) {
	if m.Sender == "" || m.SenderType == "BOT" || m.QuotedMessage != "" {
		return 0, false
	}
	found := -1
	for i, a := range asks {
		if a.PersonUser != m.Sender || a.ClosedAt != nil || a.AnswerState != "" {
			continue
		}
		if found >= 0 {
			return 0, false
		}
		found = i
	}
	if found < 0 || !m.Created.After(asks[found].ReadTo) {
		return 0, false
	}
	_, ok := only(asks[found], m.Text)
	return found, ok
}

// only reads a text that is one choice's word and nothing else. A question
// asked in words has yes and no for its choices.
func only(a store.PeopleAsk, text string) (string, bool) {
	choices := choicesOf(a)
	if len(choices) == 0 {
		choices = []Choice{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No"}}
	}
	c, rest, ok := pick(choices, text)
	return c.Label, ok && rest == "" && !strings.Contains(text, "?")
}

// bareAnswer takes a choice without a code when it is the next thing said
// after the message: as the answer if that does no harm, else the person is
// told, once, what to send. Said later it may mean anything, and is not ours.
func (p *People) bareAnswer(ctx context.Context, a store.PeopleAsk, m gchat.Message) (bool, error) {
	ms, err := p.chat.Messages(ctx, a.Space, a.CreatedAt.Add(-clockSkew), readPage)
	if err != nil {
		return false, err
	}
	asked, next := false, ""
	for _, o := range ms {
		if o.Name == a.Message {
			asked = true
		} else if own := o.Sender != a.PersonUser && strings.HasPrefix(o.Text, a.Code+": "); asked && !own && o.SenderType != "BOT" {
			next = o.Name
			break
		}
	}
	if next != m.Name {
		return false, nil
	}
	if a.Harmless {
		return true, p.answer(a, strings.TrimSpace(m.Text), m)
	}
	label, _ := only(a, m.Text)
	return true, p.repo.NotePeopleAsk(a.ID, m.Name, fmt.Sprintf("Not recorded yet. To answer %q with %s, please send: %s %s",
		clip(strings.SplitN(a.Text, "\n", 2)[0], 120), label, label, a.Code), m.Created, p.cfg.Now())
}

// answered finds the ask a message answers: written by the very user the
// address is, naming the ask's code or quoting its message. Nothing else
// counts, however few asks are open. rest is the message without the code.
func answered(asks []store.PeopleAsk, m gchat.Message) (int, string, bool) {
	if m.Sender == "" || m.SenderType == "BOT" {
		return 0, "", false
	}
	words := strings.Fields(m.Text)
	for w, word := range words {
		code := strings.Trim(word, trimPunct)
		for i, a := range asks {
			if a.PersonUser != m.Sender || !strings.EqualFold(code, a.Code) {
				continue
			}
			before := strings.Join(words[:w], " ")
			if _, choice := only(a, before); w > 1 && !choice {
				continue // a code further on counts only right after a choice
			}
			_, after, _ := strings.Cut(m.Text, word)
			return i, strings.TrimSpace(before + " " + strings.TrimLeft(after, " \t\r\n:,-")), true
		}
	}
	for i, a := range asks {
		if a.PersonUser == m.Sender && (m.QuotedMessage != "" && m.QuotedMessage == a.Message ||
			m.ThreadReply && m.Thread != "" && m.Thread == a.Thread) {
			return i, strings.TrimSpace(m.Text), true
		}
	}
	return 0, "", false
}

// answer writes down what a message means for its ask: the answer, or the line
// that says why it is none.
func (p *People) answer(a store.PeopleAsk, rest string, m gchat.Message) error {
	note := func(line string) error {
		return p.repo.NotePeopleAsk(a.ID, m.Name, line, m.Created, p.cfg.Now())
	}
	switch {
	case a.ClosedAt != nil:
		return note("Already done. " + a.CloseText)
	case a.AnswerState != "":
		return note("Your first answer counts: " + said(a))
	}
	choice, text := "", rest
	if choices := choicesOf(a); len(choices) > 0 {
		c, reason, ok := pick(choices, rest)
		switch {
		case !ok:
			return note("Not recorded. " + howToAnswer(a.Code, choices))
		case c.NeedsReason && reason == "":
			return note(fmt.Sprintf("Not recorded: %q needs a reason. Reply \"%s %s <reason>\".", c.Label, a.Code, c.Label))
		}
		choice, text = c.ID, reason
	} else if rest == "" {
		return note("Not recorded: the answer is empty.")
	}
	won, err := p.repo.AnswerPeopleAsk(a.ID, m.Name, choice, text, m.Created, p.cfg.Now())
	if err == nil && !won { // closed since it was read
		return note("Already done.")
	}
	return err
}

// handOver gives a stored answer to the asker, whose word on it is final.
func (p *People) handOver(ctx context.Context, a store.PeopleAsk, now time.Time) {
	status, body, err := p.call(ctx, a)
	switch {
	case err == nil && status/100 == 2:
		p.stored(a, p.repo.SettlePeopleAnswer(a.ID, store.PeopleAnswerTaken, "Recorded: "+said(a)))
	case err == nil && status == http.StatusConflict:
		line := "Already done. " + body
		if a.ClosedAt == nil {
			// The closing line says it; the asker's own close then changes nothing.
			if _, err := p.repo.ClosePeopleAsk(a.Key, strings.TrimSpace(line), now); err != nil {
				p.stored(a, err)
				return
			}
			line = ""
		}
		p.stored(a, p.repo.SettlePeopleAnswer(a.ID, store.PeopleAnswerTaken, strings.TrimSpace(line)))
	case err == nil && status == http.StatusBadRequest:
		p.stored(a, p.repo.SettlePeopleAnswer(a.ID, "", strings.TrimSpace("Not recorded. "+body)))
	case err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden):
		p.log.Warn("the asker refused a person's answer", zap.String("ask", a.Code), zap.Int("status", status))
		p.stored(a, p.repo.SettlePeopleAnswer(a.ID, store.PeopleAnswerTaken, "Not recorded: this can no longer be answered here."))
	default:
		p.log.Warn("a person's answer not handed over; tried again", zap.String("ask", a.Code),
			zap.Int("status", status), zap.Int("try", a.AnswerTries+1), zap.Error(err))
		p.stored(a, p.repo.RetryPeopleAnswer(a.ID, now.Add(backoff(a.AnswerTries))))
	}
}

func (p *People) call(ctx context.Context, a store.PeopleAsk) (int, string, error) {
	body, _ := json.Marshal(map[string]string{"choice": a.Choice, "text": a.Answer})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.CallbackURL, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.CallbackToken != "" {
		req.Header.Set("Authorization", "Bearer "+a.CallbackToken)
	}
	resp, err := p.cfg.HTTP.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	var out struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, clip(strings.TrimSpace(out.Error), maxNote), nil
}

func (p *People) stored(a store.PeopleAsk, err error) {
	if err != nil {
		p.log.Warn("message to a person not written down", zap.String("ask", a.Code), zap.Error(err))
	}
}

// backoff is the wait after the nth failed try: 30s, doubling to 10m.
func backoff(tries int) time.Duration {
	if tries > 4 {
		return 10 * time.Minute
	}
	return 30 * time.Second << tries
}

func choicesOf(a store.PeopleAsk) []Choice {
	var out []Choice
	_ = json.Unmarshal([]byte(a.ChoicesJSON), &out)
	return out
}

func fold(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// pick reads which choice an answer names, by id, by label or by a usual word
// for it, and what follows as the reason. The longest name wins, so that "ok
// with changes" is never read as "ok".
func pick(choices []Choice, text string) (Choice, string, bool) {
	words := strings.Fields(text)
	var best Choice
	most := 0
	for _, c := range choices {
		for _, name := range []string{c.ID, c.Label} {
			nw := strings.Fields(name)
			if len(nw) <= most || len(nw) > len(words) {
				continue
			}
			same := true
			for i := range nw {
				same = same && strings.EqualFold(strings.Trim(nw[i], trimPunct), strings.Trim(words[i], trimPunct))
			}
			if same {
				best, most = c, len(nw)
			}
		}
	}
	if most == 0 && len(words) > 0 {
		ids := make([]string, len(choices))
		for i, c := range choices {
			ids[i] = fold(c.ID)
		}
		if id, ok := matchOption(ids, words[0]); ok {
			for _, c := range choices {
				if fold(c.ID) == id {
					best, most = c, 1
				}
			}
		}
	}
	if most == 0 {
		return Choice{}, "", false
	}
	return best, strings.TrimSpace(strings.TrimLeft(strings.Join(words[most:], " "), trimPunct+" ")), true
}

func said(a store.PeopleAsk) string {
	for _, c := range choicesOf(a) {
		if c.ID == a.Choice {
			return c.Label
		}
	}
	return clip(a.Answer, 200)
}

func personText(in PersonMessage, code string) string {
	out := clip(in.Text, maxPersonText)
	if in.Link != "" {
		out += "\n" + in.Link
	}
	switch {
	case len(in.Choices) > 0:
		out += "\n" + howToAnswer(code, in.Choices)
	case in.Reply:
		out += fmt.Sprintf("\nReply \"%s <your answer>\", or quote this message in your reply.", code)
	default:
		out += "\nRef " + code
	}
	return out
}

func howToAnswer(code string, choices []Choice) string {
	names := make([]string, len(choices))
	for i, c := range choices {
		names[i] = c.Label
		if c.NeedsReason {
			names[i] += " <reason>"
		}
	}
	return fmt.Sprintf("Reply \"%s <choice>\", or quote the message with your choice: %s", code, strings.Join(names, " | "))
}

func clip(s string, most int) string {
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}
