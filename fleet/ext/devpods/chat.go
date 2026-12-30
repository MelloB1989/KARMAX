package devpods

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options are how a chat is opened. Take up a chat with Chat, or start one with
// Profile; Title, Subject and Text, its first message, may be left out of a start.
type Options struct {
	Chat string

	Profile, Title, Subject, Text string
	ID                            string // of the start; "" for a new one. The same again never makes two chats

	// Dir is where backups are kept, each chat's in a folder of its own; "" keeps none.
	Dir string
	// Access is what the person allows for this chat; see Chat.Offer.
	Access []Offered
	// Kinds answer requests, by the kind's name. They come before the built-in
	// ones (GitHubToken, AWSKeys), or stand beside them for a kind of your own.
	Kinds map[string]Kind
	// Confirm asks the person at the keyboard for an entry that is marked ask,
	// and says whether they said yes. It is called for one request at a time;
	// ctx ends when the request is over, and the question should go then. A yes
	// holds for this chat, kind and name for an hour, in this Chat alone.
	// Without Confirm such a request is refused.
	Confirm func(ctx context.Context, a Ask) bool
}

// Chat is a chat that runs in a devpod. Its methods may be called at once.
type Chat struct {
	c   *Client
	id  string
	opt Options

	mu     sync.Mutex
	cursor string
	offer  []Offered
	live   bool                          // a stream is open
	asks   map[string]context.CancelFunc // the requests that are being answered, by id
	here   map[string]bool               // requests by id: true came on this stream, false was told as over before it came
	yes    map[thing]time.Time           // until when a person's yes holds
	fresh  bool                          // a message went out that needs no backup
	told   func(Event)                   // of the Stream that runs

	offering sync.Mutex // one offer at a time, so that the last one stays
	resuming sync.Mutex // one resume at a time
	telling  sync.Mutex // one event at a time
	confirm  gate       // one question to the person at a time
	saving   gate       // one at a time at the backup's file
}

// thing is what a yes is for.
type thing struct{ kind, name string }

// gate is a lock that a context ends the wait for.
type gate chan struct{}

func (g gate) enter(ctx context.Context) error {
	select {
	case g <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g gate) leave() { <-g }

// Session is what fleetd says of a chat.
type Session struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Profile string `json:"profile"`
	Status  string `json:"status"` // queued, paused, starting, working, asking, idle, asleep, ended
	Why     string `json:"why,omitempty"`
	Place   int    `json:"place,omitempty"` // in the queue, 1 is next
	Devpod  *State `json:"devpod"`          // nil for a chat without one

	Owner string `json:"owner"`
	Last  *struct {
		Text string    `json:"text"`
		Time time.Time `json:"time"`
	} `json:"last,omitempty"`
}

// Message is one whole message of a chat.
type Message struct {
	ID   string    `json:"id"`
	Role string    `json:"role"` // user, assistant
	Text string    `json:"text"`
	Time time.Time `json:"time"`

	// Question is what the message asks; Text has it in plain words, and Said is Text without it.
	Question *Question `json:"question,omitempty"`
	Said     string    `json:"said,omitempty"`
	Answers  string    `json:"answers,omitempty"` // the question's id, for a user's message that answered one
}

var (
	ErrNoDevpod = errors.New("this chat does not run in a devpod")
	ErrEnded    = errors.New("this chat has ended")
	// ErrNoBackup: the devpod is gone and there is no backup here. Send with
	// Fresh goes on from the messages alone.
	ErrNoBackup = errors.New("the devpod is gone, and this machine has no backup of the chat")
	// ErrOlderBackup: the devpod is gone and its newest backup is not the one
	// that is here. Resume(ctx, true) takes the older one.
	ErrOlderBackup = errors.New("the devpod is gone, and this machine has an older backup of the chat than its last")
)

const pathChats = "/v1/chat/sessions"

// A chat's id becomes part of paths, here and at fleetd.
var chatID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

// Open starts a chat, or takes one up. While nobody answers it goes on trying
// until ctx ends, and never makes two chats of one start.
func (c *Client) Open(ctx context.Context, o Options) (*Chat, error) {
	h := &Chat{c: c, opt: o, id: o.Chat, offer: cloneOffer(o.Access),
		asks: map[string]context.CancelFunc{}, yes: map[thing]time.Time{}, confirm: make(gate, 1), saving: make(gate, 1)}
	if o.Chat == "" {
		in := map[string]any{"profile": o.Profile, "id": o.ID}
		if o.ID == "" {
			in["id"] = newID()
		}
		if o.Title != "" {
			in["title"] = o.Title
		}
		if o.Text != "" {
			in["text"] = o.Text
		}
		if o.Subject != "" {
			in["subject"] = o.Subject
		} else {
			in["new"] = true
		}
		var s Session
		if err := until(ctx, func() error { return c.call(ctx, "POST", pathChats, in, &s) }); err != nil {
			return nil, err
		}
		h.id = s.ID
	}
	if !chatID.MatchString(h.id) {
		return nil, fmt.Errorf("%.100q is no id of a chat", h.id)
	}
	var s Session
	err := until(ctx, func() (err error) { s, err = h.Session(ctx); return err })
	switch {
	case err != nil:
		return nil, err
	case s.Devpod == nil:
		return nil, ErrNoDevpod
	case s.Status == "ended":
		return nil, ErrEnded
	}
	if o.Dir != "" {
		renew(o.Dir, h.id, time.Now())
		sweep(o.Dir, h.id, time.Now())
	}
	return h, nil
}

// Chats are this login's own chats with a devpod that have not ended, the last used first.
func (c *Client) Chats(ctx context.Context) ([]Session, error) {
	var who struct{ Name string }
	if err := c.call(ctx, "GET", "/v1/whoami", nil, &who); err != nil {
		return nil, err
	}
	var l struct{ Sessions []Session }
	if err := c.call(ctx, "GET", pathChats, nil, &l); err != nil {
		return nil, err
	}
	l.Sessions = slices.DeleteFunc(l.Sessions, func(s Session) bool { // an admin's list has everybody's
		return s.Devpod == nil || s.Status == "ended" || !strings.EqualFold(s.Owner, who.Name) || !chatID.MatchString(s.ID)
	})
	used := func(s Session) time.Time {
		if s.Last == nil {
			return time.Time{}
		}
		return s.Last.Time
	}
	slices.SortStableFunc(l.Sessions, func(a, b Session) int { return used(b).Compare(used(a)) })
	return l.Sessions, nil
}

// ID is the chat's own, to take it up again.
func (h *Chat) ID() string { return h.id }

func (h *Chat) path(rest string) string { return pathChats + "/" + h.id + rest }

// Session is the chat as it is now.
func (h *Chat) Session(ctx context.Context) (Session, error) {
	var s Session
	return s, h.c.call(ctx, "GET", h.path(""), nil, &s)
}

// History is the chat's last n messages. A Stream that begins after it goes on
// from there; without it a chat's stream begins with its first message.
func (h *Chat) History(ctx context.Context, n int) ([]Message, error) {
	var p struct {
		Messages []Message `json:"messages"`
		Cursor   string    `json:"cursor"`
	}
	if err := h.c.call(ctx, "GET", h.path("/messages?last="+strconv.Itoa(n)), nil, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.cursor = p.Cursor
	h.mu.Unlock()
	return p.Messages, nil
}

// Note is a message to a chat.
type Note struct {
	Text string
	ID   string // "" for a new one. The same again is not said twice
	// Fresh goes on without the files when the devpod is gone; it means nothing while there is one.
	Fresh bool
}

// Send says something in the chat. When its devpod is gone it is resumed from
// the backup first; see ErrNoBackup and ErrOlderBackup, with which nothing was
// sent. While nobody answers it goes on trying until ctx ends.
func (h *Chat) Send(ctx context.Context, n Note) error {
	if n.ID == "" {
		n.ID = newID()
	}
	in := map[string]any{"text": n.Text, "id": n.ID}
	if n.Fresh {
		var s Session
		if err := until(ctx, func() (err error) { s, err = h.Session(ctx); return err }); err != nil {
			return err
		}
		if s.Devpod != nil && s.Devpod.State == Lost {
			in["fresh"] = true
			h.mu.Lock()
			h.fresh = true
			h.mu.Unlock()
		}
	} else if err := h.Resume(ctx, false); err != nil {
		return err
	}
	return until(ctx, func() error { return h.c.call(ctx, "POST", h.path("/messages"), in, nil) })
}

// Stop ends the answer that is being written, and says whether there was one.
// fleetd answers 404 where it cannot do that yet.
func (h *Chat) Stop(ctx context.Context) (bool, error) {
	var r struct{ Stopped bool }
	return r.Stopped, h.c.call(ctx, "POST", h.path("/stop"), struct{}{}, &r)
}

// End ends the chat; its owner's devpod is destroyed with their last one. Its backups here stay.
func (c *Client) End(ctx context.Context, chat string) error {
	if !chatID.MatchString(chat) {
		return fmt.Errorf("%.100q is no id of a chat", chat)
	}
	return c.call(ctx, "DELETE", pathChats+"/"+chat, nil, nil)
}

// login is what a person's login may be made of, as a part of a path.
var login = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._%+@-]{0,253}$`)

// Destroy is for an admin: the devpod of a person goes, by their login, with
// what is in it of all of their chats. The chats and their backups stay the person's.
func (c *Client) Destroy(ctx context.Context, owner string) error {
	if !login.MatchString(owner) {
		return fmt.Errorf("%.100q is no login", owner)
	}
	return c.call(ctx, "DELETE", PathList+"/"+url.PathEscape(owner), nil, nil)
}

// Access is what may be asked for, and what the person's devpod was given: all
// of their chats share it.
func (h *Chat) Access(ctx context.Context) (a Access, err error) {
	return a, h.c.call(ctx, "GET", h.path(PathAccess), nil, &a)
}

// Wipe takes everything that was handed over out of the devpod now, and forgets
// each yes. how is Wiped once the devpod has confirmed it. Anything else is an
// order that it has not confirmed: it cannot be reached at the moment, and
// wipes as soon as it can be, or by itself within WipeAfter.
func (h *Chat) Wipe(ctx context.Context) (how string, err error) {
	h.mu.Lock()
	clear(h.yes)
	h.mu.Unlock()
	var r struct{ How string }
	err = h.c.call(ctx, "DELETE", h.path(PathAccess), nil, &r)
	return r.How, err
}

// tell gives an event to the caller of Stream, one at a time.
func (h *Chat) tell(name string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	h.pass(Event{Name: name, Data: b})
}

func (h *Chat) pass(e Event) {
	h.telling.Lock()
	defer h.telling.Unlock()
	h.mu.Lock()
	told := h.told
	h.mu.Unlock()
	if told != nil {
		told(e)
	}
}
