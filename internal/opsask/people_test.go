package opsask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const me = "users/1"

// fakeDirect is Google Chat in memory: a one-to-one chat per known address.
type fakeDirect struct {
	mu       sync.Mutex
	now      func() time.Time
	users    map[string]string // address -> user
	msgs     map[string][]gchat.Message
	byReq    map[string]string
	findErr  error
	failPost int  // posts to fail before they are made
	lose     int  // posts to make and then report as failed
	forget   bool // take a repeated request ID for a new message, as another path would
	posts    int
	onPost   func()
	readErr  error
	log      *store.Store // keeps what is posted, as comms.Guarded does
}

func (f *fakeDirect) Find(_ context.Context, email string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findErr != nil {
		return "", "", f.findErr
	}
	u, ok := f.users[email]
	if !ok {
		return "", "", ErrNoChat
	}
	return "spaces/" + strings.TrimPrefix(u, "users/"), u, nil
}

func (f *fakeDirect) add(space string, m gchat.Message) gchat.Message {
	n := len(f.msgs[space]) + 1
	m.Name, m.Space = fmt.Sprintf("%s/messages/%d", space, n), space
	if m.Thread == "" {
		m.Thread = fmt.Sprintf("%s/threads/%d", space, n)
	}
	m.Created = f.now().Add(time.Duration(n) * time.Millisecond)
	f.msgs[space] = append(f.msgs[space], m)
	return m
}

func (f *fakeDirect) Post(_ context.Context, space, thread, text, requestID string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPost > 0 {
		f.failPost--
		return "", "", errors.New("503")
	}
	if id, ok := f.byReq[requestID]; ok && !f.forget {
		return "", id, nil
	}
	f.posts++
	if f.log != nil {
		_, _ = f.log.SendStarts("gchat", "me@example.com", "notice", text, f.now())
	}
	m := f.add(space, gchat.Message{Text: text, Sender: me, SenderType: "HUMAN"})
	f.byReq[requestID] = m.Name
	if f.onPost != nil {
		f.onPost()
	}
	if f.lose > 0 {
		f.lose--
		return "", "", errors.New("connection reset")
	}
	return m.Thread, m.Name, nil
}

func (f *fakeDirect) Messages(_ context.Context, space string, after time.Time, max int) ([]gchat.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	var out []gchat.Message
	for _, m := range f.msgs[space] {
		if m.Created.After(after) && len(out) < max {
			out = append(out, m)
		}
	}
	return out, nil
}

// says is somebody writing in a space.
func (f *fakeDirect) says(space string, m gchat.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m.SenderType == "" {
		m.SenderType = "HUMAN"
	}
	f.add(space, m)
}

func (f *fakeDirect) texts(space string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.msgs[space] {
		if m.Sender == me {
			out = append(out, m.Text)
		}
	}
	return out
}

type peopleRig struct {
	t      *testing.T
	p      *People
	chat   *fakeDirect
	db     *store.Store
	clock  time.Time
	mu     sync.Mutex
	got    []map[string]string // callback bodies
	auth   []string
	status int
	reply  string
	url    string
}

func newPeopleRig(t *testing.T) *peopleRig {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "people.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &peopleRig{t: t, db: db, clock: time.Now(), status: 200}
	r.chat = &fakeDirect{now: r.now, users: map[string]string{"asha@example.com": "users/2", "lee@example.com": "users/3"},
		msgs: map[string][]gchat.Message{}, byReq: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var b map[string]string
		_ = json.NewDecoder(q.Body).Decode(&b)
		r.got, r.auth = append(r.got, b), append(r.auth, q.Header.Get("Authorization"))
		w.WriteHeader(r.status)
		_, _ = w.Write([]byte(r.reply))
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL + "/v1/requests/7/chat"
	r.restart()
	return r
}

func (r *peopleRig) now() time.Time { return r.clock }

// restart is a new process over the same store.
func (r *peopleRig) restart() {
	r.p = NewPeople(r.db, r.chat, PeopleConfig{Now: r.now, Wait: time.Nanosecond}, nil)
}

func (r *peopleRig) sweep() {
	r.clock = r.clock.Add(time.Second)
	r.p.Sweep(context.Background())
}

func (r *peopleRig) message(key, email string) PersonMessage {
	return PersonMessage{Email: email, Text: "Ship it?", Link: "https://example.com/7", Key: key, Request: "7", CallbackURL: r.url, CallbackToken: "tok-" + key,
		Choices: []Choice{{ID: "approve", Label: "Approve"}, {ID: "changes", Label: "Ask for changes", NeedsReason: true}}}
}

func (r *peopleRig) send(m PersonMessage) store.PeopleAsk {
	r.t.Helper()
	if _, err := r.p.Send(context.Background(), m); err != nil {
		r.t.Fatal(err)
	}
	r.sweep()
	return r.row(m.Key)
}

func (r *peopleRig) row(key string) store.PeopleAsk {
	r.t.Helper()
	a, err := r.db.PeopleAskByKey(key)
	if err != nil {
		r.t.Fatal(err)
	}
	return a
}

func (r *peopleRig) last(space string) string {
	ts := r.chat.texts(space)
	if len(ts) == 0 {
		return ""
	}
	return ts[len(ts)-1]
}

func TestPersonAnswersAndTheAskerGetsIt(t *testing.T) {
	r := newPeopleRig(t)
	a := r.send(r.message("k1", "Asha@example.com"))
	if a.State != "sent" || !strings.Contains(r.last("spaces/2"), a.Code) || !strings.Contains(r.last("spaces/2"), "https://example.com/7") {
		t.Fatalf("not posted: %+v %q", a, r.last("spaces/2"))
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: strings.ToLower(a.Code) + " ask for changes: the title is wrong"})
	r.sweep()
	if len(r.got) != 1 || r.got[0]["choice"] != "changes" || r.got[0]["text"] != "the title is wrong" || r.auth[0] != "Bearer tok-k1" {
		t.Fatalf("callback %v %v", r.got, r.auth)
	}
	if !strings.Contains(r.last("spaces/2"), "Recorded: Ask for changes") {
		t.Errorf("the person was told %q", r.last("spaces/2"))
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: a.Code + " approve"})
	r.sweep()
	r.sweep()
	if len(r.got) != 1 || !strings.Contains(r.last("spaces/2"), "first answer counts") {
		t.Errorf("a second answer went through: %v, %q", r.got, r.last("spaces/2"))
	}
}

func TestOnlyTheVerifiedPersonAnswers(t *testing.T) {
	r := newPeopleRig(t)
	a := r.send(r.message("k1", "asha@example.com"))
	b := r.send(r.message("k2", "lee@example.com"))
	r.chat.says("spaces/2", gchat.Message{Sender: "users/9", Text: a.Code + " approve"})
	r.chat.says("spaces/2", gchat.Message{Text: a.Code + " approve"})
	r.chat.says("spaces/2", gchat.Message{Sender: me, Text: a.Code + " approve"})
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", SenderType: "BOT", Text: a.Code + " approve"})
	r.chat.says("spaces/3", gchat.Message{Sender: "users/3", Text: a.Code + " approve"}) // another person's code
	r.chat.says("spaces/2", gchat.Message{Sender: "users/9", Text: "yes", QuotedMessage: a.Message})
	r.chat.says("spaces/2", gchat.Message{Sender: me, Text: "yes", Thread: a.Thread, ThreadReply: true})
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "approve"}) // not the next thing said, and no code
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "yes", Thread: a.Thread})
	r.sweep()
	if len(r.got) != 0 || r.row("k1").AnswerState != "" || r.row("k2").AnswerState != "" {
		t.Fatalf("decided by somebody else: %v", r.got)
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "yes", QuotedMessage: a.Message})
	r.chat.says("spaces/3", gchat.Message{Sender: "users/3", Text: "Approved!", Thread: b.Thread, ThreadReply: true})
	r.sweep()
	if len(r.got) != 2 || r.got[0]["choice"] != "approve" || r.got[1]["choice"] != "approve" {
		t.Fatalf("a quoted answer did not count: %v", r.got)
	}
}

func TestSameKeyIsOneMessageAcrossARestart(t *testing.T) {
	r := newPeopleRig(t)
	m := r.message("k1", "asha@example.com")
	r.send(m)
	r.restart()
	st, err := r.p.Send(context.Background(), m)
	r.sweep()
	if err != nil || st.State != "sent" || r.chat.posts != 1 {
		t.Fatalf("%+v %v, %d posts", st, err, r.chat.posts)
	}
	m.Email = "lee@example.com"
	if _, err := r.p.Send(context.Background(), m); !errors.Is(err, ErrKeyTaken) {
		t.Errorf("the key served another person: %v", err)
	}
}

func TestAFailedPostIsTriedAgain(t *testing.T) {
	r := newPeopleRig(t)
	r.chat.failPost = 2
	if a := r.send(r.message("k1", "asha@example.com")); a.State != "queued" || a.Error == "" {
		t.Fatalf("%+v", a)
	}
	r.restart()
	r.sweep() // too early
	if r.chat.failPost != 1 {
		t.Fatal("tried again at once")
	}
	for i := 0; i < 2; i++ {
		r.clock = r.clock.Add(2 * time.Minute)
		r.sweep()
	}
	if a := r.row("k1"); a.State != "sent" || r.chat.posts != 1 {
		t.Fatalf("%+v, %d posts", a, r.chat.posts)
	}
}

func TestAPostWhoseOutcomeWasLostIsNotRepeated(t *testing.T) {
	r := newPeopleRig(t)
	r.chat.lose, r.chat.forget = 1, true
	r.send(r.message("k1", "asha@example.com"))
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: r.row("k1").Code + " approve"}) // answered already
	r.restart()
	r.clock = r.clock.Add(time.Minute)
	r.sweep()
	a := r.row("k1")
	if a.State != "sent" || a.Message != "spaces/2/messages/1" || strings.Count(strings.Join(r.chat.texts("spaces/2"), "\n"), "Ship it?") != 1 {
		t.Fatalf("%+v %q", a, r.chat.texts("spaces/2"))
	}
	if len(r.got) != 1 {
		t.Errorf("the answer given meanwhile was lost: %v", r.got)
	}
}

func TestNoChatIsReportedAndTriedAfresh(t *testing.T) {
	r := newPeopleRig(t)
	m := r.message("k1", "new@example.com")
	if a := r.send(m); a.State != "no_chat" {
		t.Fatalf("%+v", a)
	}
	r.chat.users["new@example.com"] = "users/4"
	if a := r.send(m); a.State != "sent" || a.Space != "spaces/4" {
		t.Fatalf("%+v", a)
	}
}

func TestClosedElsewhere(t *testing.T) {
	r := newPeopleRig(t)
	a := r.send(r.message("k1", "asha@example.com"))
	r.chat.failPost = 1
	for i := 0; i < 3; i++ {
		if st, err := r.p.Close("k1", "Done by Lee in the app"); err != nil || st.State != "closed" {
			t.Fatalf("%+v %v", st, err)
		}
		r.sweep()
	}
	all := strings.Join(r.chat.texts("spaces/2"), "\n")
	if strings.Count(all, "Done by Lee in the app") != 1 {
		t.Fatalf("told %q", all)
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: a.Code + " approve"})
	r.sweep()
	if len(r.got) != 0 || !strings.Contains(r.last("spaces/2"), "Already done. Done by Lee in the app") {
		t.Errorf("%v, %q", r.got, r.last("spaces/2"))
	}
	if st, err := r.p.Close("never", "x"); err != nil || st.State != "unknown" {
		t.Errorf("%+v %v", st, err)
	}
	// Closed before it went out: nothing is ever posted.
	if _, err := r.p.Send(context.Background(), r.message("k2", "lee@example.com")); err != nil {
		t.Fatal(err)
	}
	_, _ = r.p.Close("k2", "Withdrawn")
	r.sweep()
	if len(r.chat.texts("spaces/3")) != 0 {
		t.Errorf("posted %q", r.chat.texts("spaces/3"))
	}
	// Closed while it was going out: the person gets the closing line too.
	r.chat.onPost = func() { r.chat.onPost = nil; _, _ = r.p.Close("k3", "Withdrawn") }
	r.send(r.message("k3", "lee@example.com"))
	r.sweep()
	if !strings.Contains(r.last("spaces/3"), "Withdrawn") {
		t.Errorf("posted %q", r.chat.texts("spaces/3"))
	}
}

func TestWhatTheAskerSaysToAnAnswer(t *testing.T) {
	r := newPeopleRig(t)
	a := r.send(r.message("k1", "asha@example.com"))
	answer := func(a store.PeopleAsk, text string) {
		r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: a.Code + " " + text})
		r.sweep()
	}
	answer(a, "changes")
	if len(r.got) != 0 || !strings.Contains(r.last("spaces/2"), "needs a reason") {
		t.Fatalf("%v %q", r.got, r.last("spaces/2"))
	}
	answer(a, "not approved")
	if len(r.got) != 0 || !strings.Contains(r.last("spaces/2"), "Not recorded") {
		t.Fatalf("%v %q", r.got, r.last("spaces/2"))
	}

	// Down: the answer is kept, across a restart, until it is taken.
	r.status = 502
	answer(a, "approve")
	r.restart()
	r.status, r.reply = 400, `{"error":"say more"}`
	r.clock = r.clock.Add(time.Minute)
	r.sweep()
	if len(r.got) != 2 || !strings.Contains(r.last("spaces/2"), "Not recorded. say more") {
		t.Fatalf("%v %q", r.got, r.last("spaces/2"))
	}
	r.status, r.reply = 409, `{"error":"Done by Lee in the app"}`
	answer(a, "approve")
	_, _ = r.p.Close("k1", "Done by Lee in the app")
	r.sweep()
	if n := strings.Count(strings.Join(r.chat.texts("spaces/2"), "\n"), "Done by Lee"); len(r.got) != 3 || n != 1 {
		t.Fatalf("told %d times; %v", n, r.got)
	}
	r.status, r.reply = 403, ""
	b := r.send(r.message("k2", "asha@example.com"))
	answer(b, "approve")
	r.clock = r.clock.Add(time.Hour)
	r.sweep()
	if len(r.got) != 4 {
		t.Errorf("a refused answer was offered again: %v", r.got)
	}
}

func TestUpdatesTakeNoAnswerAndQuestionsTakeWords(t *testing.T) {
	r := newPeopleRig(t)
	up := r.message("up", "asha@example.com")
	up.Choices, up.CallbackURL = nil, ""
	a := r.send(up)
	q := r.message("q", "asha@example.com")
	q.Choices, q.Reply = nil, true
	b := r.send(q)
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: a.Code + " approve"})
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: b.Code + ": Use Postgres, not MySQL."})
	r.sweep()
	if len(r.got) != 1 || r.got[0]["choice"] != "" || r.got[0]["text"] != "Use Postgres, not MySQL." {
		t.Fatalf("%v", r.got)
	}
}

func TestSendRefusesWhatItCannotDo(t *testing.T) {
	r := newPeopleRig(t)
	for name, change := range map[string]func(*PersonMessage){
		"no address":    func(m *PersonMessage) { m.Email = "asha" },
		"two addresses": func(m *PersonMessage) { m.Email = "a@example.com,b@example.com" },
		"a path":        func(m *PersonMessage) { m.Email = "a/b@example.com" },
		"no key":        func(m *PersonMessage) { m.Key = " " },
		"no text":       func(m *PersonMessage) { m.Text = "" },
		"foreign host":  func(m *PersonMessage) { m.CallbackURL = "https://evil.example.com/x" },
		"same choice":   func(m *PersonMessage) { m.Choices[1].Label = "approve" },
	} {
		m := r.message("k", "asha@example.com")
		change(&m)
		if _, err := r.p.Send(context.Background(), m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The running service: Send returns once the message is posted.
func TestSendWaitsForThePost(t *testing.T) {
	r := newPeopleRig(t)
	r.p = NewPeople(r.db, r.chat, PeopleConfig{Tick: time.Hour, Wait: 10 * time.Second}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.p.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	st, err := r.p.Send(ctx, r.message("k1", "asha@example.com"))
	if err != nil || st.State != "sent" {
		t.Fatalf("%+v %v", st, err)
	}
}

// The operator's own asks and a person's never meet.
func TestAPersonsAskIsNoOperatorAsk(t *testing.T) {
	r := newPeopleRig(t)
	a := r.send(r.message("k1", "asha@example.com"))
	s := New(r.db, nil, Config{}, nil)
	if _, err := s.Get(a.Code); !errors.Is(err, ErrNotFound) {
		t.Errorf("the operator's service sees it: %v", err)
	}
}

// What people really do: no code, no quote, no thread.
func TestABareWord(t *testing.T) {
	r := newPeopleRig(t)
	m := r.message("k1", "asha@example.com")
	m.Harmless = true
	r.send(m)
	r.chat.says("spaces/2", gchat.Message{Sender: "users/99", SenderType: "BOT", Text: "approve"}) // an app in the chat
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "Yes!"})
	r.sweep()
	if len(r.got) != 1 || r.got[0]["choice"] != "approve" {
		t.Fatalf("a harmless yes did not count: %v", r.got)
	}

	// One that cannot be taken back: told once what to send, and that counts.
	a := r.send(r.message("k2", "asha@example.com"))
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "ask for changes"})
	r.sweep()
	if want := `To answer "Ship it?" with Ask for changes, please send: Ask for changes ` + a.Code + ": your reason"; len(r.got) != 1 || !strings.Contains(r.last("spaces/2"), want) {
		t.Fatalf("%v, told %q", r.got, r.last("spaces/2"))
	}
	n := len(r.chat.texts("spaces/2"))
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "yes"})
	r.sweep()
	if len(r.got) != 1 || len(r.chat.texts("spaces/2")) != n {
		t.Fatalf("told again, or taken: %v %q", r.got, r.last("spaces/2"))
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "ask for changes " + strings.ToLower(a.Code) + ": wrong title"})
	r.sweep()
	if len(r.got) != 2 || r.got[1]["choice"] != "changes" || r.got[1]["text"] != "wrong title" {
		t.Fatalf("%v", r.got)
	}
}

func TestABareWordThatIsNoAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		before func(*peopleRig)
		text   string
	}{
		"a question":          {nil, "approve?"},
		"more than the word":  {nil, "yes but not today"},
		"said after a remark": {func(r *peopleRig) { r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "lunch"}) }, "yes"},
		"to the operator":     {func(r *peopleRig) { r.chat.says("spaces/2", gchat.Message{Sender: me, Text: "Lunch?"}) }, "yes"},
		"two asks are open":   {func(r *peopleRig) { r.send(r.message("k2", "asha@example.com")) }, "yes"},
	} {
		r := newPeopleRig(t)
		m := r.message("k1", "asha@example.com")
		m.Harmless = true
		r.send(m)
		if c.before != nil {
			c.before(r)
		}
		n := len(r.chat.texts("spaces/2"))
		r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: c.text})
		r.sweep()
		if len(r.got) != 0 || len(r.chat.texts("spaces/2")) != n {
			t.Errorf("%s: %v %q", name, r.got, r.last("spaces/2"))
		}
	}
}

// watched is the same chats as the account's watcher sees them.
type watched struct {
	*fakeDirect
	user string
}

func (w watched) Me(context.Context, string) (gchat.Me, error) { return gchat.Me{User: w.user}, nil }
func (w watched) Spaces(context.Context, string) ([]gchat.Space, error) {
	var out []gchat.Space
	for s, ms := range w.msgs {
		out = append(out, gchat.Space{Name: s, Type: "DIRECT_MESSAGE", LastActive: ms[len(ms)-1].Created})
	}
	return out, nil
}
func (w watched) Messages(ctx context.Context, _, space string, after time.Time, max int) ([]gchat.Message, error) {
	return w.fakeDirect.Messages(ctx, space, after, max)
}
func (w watched) LastRead(context.Context, string, string) (time.Time, error) {
	return time.Time{}, nil
}
func (w watched) Person(context.Context, string, string) (gchat.Person, error) {
	return gchat.Person{Name: "Asha"}, nil
}

type watchState map[string]gchat.State

func (s watchState) Load(a string) (gchat.State, bool, error) { st, ok := s[a]; return st, ok, nil }
func (s watchState) Save(a string, st gchat.State) error      { s[a] = st; return nil }

// watch is one tick of the account's watcher; it returns what the agents got.
func (r *peopleRig) watch(st watchState, kv map[string]string) string {
	r.t.Helper()
	return r.watchAs(me, st, kv)
}

// watchAs is the same for the account of any user in the chats.
func (r *peopleRig) watchAs(user string, st watchState, kv map[string]string) string {
	r.t.Helper()
	w := gchat.New(gchat.Config{}, watched{r.chat, user}, st, sources.Seen{
		Get: func(_, k string) (string, bool, error) { v, ok := kv[k]; return v, ok, nil },
		Set: func(_, k, v string, _ time.Duration) error { kv[k] = v; return nil }})
	w.Claims(r.p.Claim)
	var got []string
	if _, err := w.Tick(context.Background(), "me@example.com", func(e sources.Event) error {
		got = append(got, e.Data["text"].(string))
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	return strings.Join(got, "|")
}

// An answer or a word told what to send belongs to the ask; all else reaches
// the agents, exactly once, however late the ask is read and over a restart.
func TestAMessageHasOneOwner(t *testing.T) {
	r := newPeopleRig(t)
	st, kv := watchState{}, map[string]string{}
	says := func(text string) { r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: text}) }
	says("before any ask")
	if got := r.watch(st, kv); got != "before any ask" {
		t.Fatalf("without an ask: %q", got)
	}

	a := r.send(r.message("k1", "asha@example.com"))
	says("approve") // needs the code
	says("are you there")
	says(a.Code + " approve")
	says("thanks")
	r.chat.says("spaces/3", gchat.Message{Sender: "users/3", Text: "another chat"})
	for i := 0; i < 2; i++ { // the ask has not read them yet
		if got := r.watch(st, kv); strings.Contains(got, "approve") || strings.Contains(got, "thanks") {
			t.Fatalf("published before the ask had read it: %q", got)
		}
		r.restart()
	}
	r.sweep()
	r.restart()
	if got := r.watch(st, kv); got != "are you there|thanks" {
		t.Errorf("the agents got %q", got)
	}
	if got := r.watch(st, kv); got != "" {
		t.Errorf("again: %q", got)
	}
	if len(r.got) != 1 {
		t.Errorf("answers %v", r.got)
	}

	// Long closed, a code is only talk, and nobody waits for it.
	_, _ = r.p.Close("k1", "Done")
	r.sweep()
	r.clock = r.clock.Add(2 * time.Hour)
	says(a.Code + " approve")
	if got := r.watch(st, kv); got != a.Code+" approve" {
		t.Errorf("after it closed: %q", got)
	}
}

// The ask cannot read the chat, or cannot be posted: the agents get what the
// person writes in the end, and the ask does not take it as well.
func TestNothingIsHeldForEver(t *testing.T) {
	r := newPeopleRig(t)
	st, kv := watchState{}, map[string]string{}
	a := r.send(r.message("k1", "asha@example.com"))
	b := r.send(r.message("k0", "asha@example.com"))
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: a.Code + " approve"})
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "are you there"})
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "approve", QuotedMessage: b.Message})
	r.chat.readErr = errors.New("signed out")
	r.sweep()
	r.chat.readErr = nil // the watcher has another way in
	if got := r.watch(st, kv); got != "" {
		t.Fatalf("let go at once: %q", got)
	}
	r.clock = r.clock.Add(11 * time.Minute)
	if got := r.watch(st, kv); got != "are you there" {
		t.Fatalf("held for ever, or an answer given away: %q", got)
	}
	r.sweep()
	if len(r.got) != 2 {
		t.Errorf("an answer was lost: %v", r.got)
	}

	r.chat.failPost = 100
	r.send(r.message("k2", "lee@example.com"))
	r.chat.says("spaces/3", gchat.Message{Sender: "users/3", Text: "hello"})
	if got := r.watch(st, kv); got != "" {
		t.Fatalf("a message whose ask may be out was not held: %q", got)
	}
	for i := 0; i < 5; i++ {
		r.clock = r.clock.Add(11 * time.Minute)
		r.sweep()
	}
	if got := r.watch(st, kv); got != "hello" {
		t.Errorf("held for ever: %q", got)
	}
}

// The person's own account is connected here too: its agents never see the
// question or a line about it, and what one of them writes as the person is
// no answer. What the operator types themself still arrives.
func TestThePersonsOwnAgentsNeitherSeeNorAnswer(t *testing.T) {
	r := newPeopleRig(t)
	st, kv := watchState{}, map[string]string{}
	seen := func() string { return r.watchAs("users/2", st, kv) }
	r.chat.log = r.db
	up := r.message("up", "asha@example.com")
	up.Choices, up.CallbackURL = nil, ""
	r.send(up)
	a := r.send(r.message("k1", "asha@example.com"))
	r.chat.says("spaces/2", gchat.Message{Sender: me, Text: "lunch?"})
	if got := seen(); got != "" {
		t.Fatalf("before the ask read: %q", got)
	}
	r.sweep()
	if got := seen(); got != "lunch?" {
		t.Fatalf("the person's agents got %q", got)
	}
	r.chat.says("spaces/2", gchat.Message{Sender: me, Text: "see above", QuotedMessage: a.Message})
	r.sweep()
	if got := seen(); got != "" {
		t.Fatalf("the quoted question reached them: %q", got)
	}

	// An agent as the person: with its message named, and with the outcome lost.
	for i, name := range []bool{true, false} {
		text := fmt.Sprintf("Approve %s: number %d", a.Code, i)
		id, err := r.db.SendStarts("gchat", "asha@example.com", "", text, r.clock)
		if err != nil {
			t.Fatal(err)
		}
		r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: text})
		if ms := r.chat.msgs["spaces/2"]; name {
			if err := r.db.SendEnds(id, ms[len(ms)-1].Name, true); err != nil {
				t.Fatal(err)
			}
		}
		r.sweep()
		r.restart()
		r.sweep()
	}
	if len(r.got) != 0 || r.row("k1").AnswerState != "" {
		t.Fatalf("an agent answered as the person: %v", r.got)
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "Approve " + a.Code})
	r.sweep()
	if len(r.got) != 1 {
		t.Fatalf("the person's own answer did not count: %v", r.got)
	}
	r.sweep()
	if got := seen(); got != "" {
		t.Errorf("a line about the ask reached them: %q", got)
	}
}

func TestTwoCodesInOneMessageSettleNothing(t *testing.T) {
	r := newPeopleRig(t)
	a, b := r.send(r.message("k1", "asha@example.com")), r.send(r.message("k2", "asha@example.com"))
	for _, m := range []gchat.Message{
		{Text: "yes " + a.Code + ", ask for changes " + b.Code + ": too early"},
		{Text: "approve " + a.Code, QuotedMessage: b.Message},
	} {
		n := len(r.chat.texts("spaces/2"))
		m.Sender = "users/2"
		r.chat.says("spaces/2", m)
		r.sweep()
		told := r.chat.texts("spaces/2")[n:]
		if len(r.got) != 0 || len(told) != 2 || !strings.HasPrefix(told[0], a.Code) || !strings.HasPrefix(told[1], b.Code) {
			t.Fatalf("%q: %v, told %q", m.Text, r.got, told)
		}
	}
}

// A question for the person's own words takes nothing that does not name it: the assistant gets what they write.
func TestAnOrdinaryMessageIsNoAnswerInWords(t *testing.T) {
	for how, answer := range map[string]func(a store.PeopleAsk) gchat.Message{
		"by its code": func(a store.PeopleAsk) gchat.Message { return gchat.Message{Text: a.Code + " blue\nor green"} },
		"by a quote": func(a store.PeopleAsk) gchat.Message {
			return gchat.Message{Text: "blue\nor green", QuotedMessage: a.Message}
		},
		"in its thread": func(a store.PeopleAsk) gchat.Message {
			return gchat.Message{Text: "blue\nor green", Thread: a.Thread, ThreadReply: true}
		},
	} {
		r := newPeopleRig(t)
		st, kv := watchState{}, map[string]string{}
		q := r.message("q", "asha@example.com")
		q.Text, q.Choices, q.Reply, q.Harmless = "Which colour?", nil, true, true
		a := r.send(q)
		n := len(r.chat.texts("spaces/2"))
		for _, text := range []string{"blue", "yes", "and lunch?"} {
			r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: text})
			r.sweep()
			if got := r.watch(st, kv); got != text {
				t.Errorf("%s: of %q the assistant got %q", how, text, got)
			}
		}
		if len(r.got) != 0 || len(r.chat.texts("spaces/2")) != n {
			t.Fatalf("%s: taken as the answer %v, or told %q", how, r.got, r.last("spaces/2"))
		}
		m := answer(a)
		m.Sender = "users/2"
		r.chat.says("spaces/2", m)
		r.sweep()
		if len(r.got) != 1 || r.got[0]["text"] != "blue\nor green" {
			t.Fatalf("%s: %v", how, r.got)
		}
		if got := r.watch(st, kv); got != "" {
			t.Errorf("%s: the assistant got the answer too: %q", how, got)
		}
	}
}

func TestADangerousChoiceNeedsTheCode(t *testing.T) {
	r := newPeopleRig(t)
	m := r.message("k1", "asha@example.com")
	m.Harmless, m.Choices[0].Danger = true, true
	r.send(m)
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "yes"})
	r.sweep()
	if len(r.got) != 0 || !strings.Contains(r.last("spaces/2"), "please send") {
		t.Fatalf("%v %q", r.got, r.last("spaces/2"))
	}
}

// A yes with more words, by code, quote or thread: one line back, nothing more.
func TestAYesWithWordsIsNotRecorded(t *testing.T) {
	r := newPeopleRig(t)
	m := r.message("k1", "asha@example.com")
	m.Choices = append(m.Choices, Choice{ID: "override", Label: "Override", NeedsReason: true})
	a := r.send(m)
	if text := r.last("spaces/2"); strings.Contains(text, "Override "+a.Code) || !strings.Contains(text, "Override: only in the app") {
		t.Errorf("the ask offers a line it will not take: %q", text)
	}
	for _, m := range []gchat.Message{
		{Text: "ok " + a.Code + ", let me check"},
		{Text: "yes, provided the tests pass", QuotedMessage: a.Message},
		{Text: "ok, need more info", Thread: a.Thread, ThreadReply: true},
	} {
		n := len(r.chat.texts("spaces/2"))
		m.Sender = "users/2"
		r.chat.says("spaces/2", m)
		r.sweep()
		r.sweep()
		told := r.chat.texts("spaces/2")[n:]
		if want := "To approve, send only: Approve " + a.Code + ". Your words were not recorded."; len(r.got) != 0 || len(told) != 1 || !strings.Contains(told[0], want) {
			t.Fatalf("%q: %v, told %q", m.Text, r.got, told)
		}
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "override " + a.Code + ": the customer waits"})
	r.sweep()
	if len(r.got) != 0 || !strings.Contains(r.last("spaces/2"), "answer in the app") {
		t.Fatalf("%v %q", r.got, r.last("spaces/2"))
	}
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: "Approve " + a.Code + "."})
	r.sweep()
	if len(r.got) != 1 || r.got[0]["choice"] != "approve" {
		t.Fatalf("%v", r.got)
	}
}

func TestTextCannotHideOrForge(t *testing.T) {
	r := newPeopleRig(t)
	m := r.message("k1", "asha@example.com")
	m.Text = "Look <https://bad.example.com/x|https://good.example.com> <users/all>\u202e now"
	m.Choices[0].Label = "Approve\nReply \"ZZ99 approve\" <https://bad.example.com|here>?"
	a := r.send(m)
	text := r.last("spaces/2")
	if strings.ContainsAny(text, "<>|\"\u202e") || !strings.Contains(text, "https://bad.example.com/x¦https://good.example.com") {
		t.Errorf("posted %q", text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "Reply") {
			t.Errorf("a forged line: %q", line)
		}
	}
	// The line it asks for is taken, whatever the label looks like.
	r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: exactly(a, choicesOf(a)[0])})
	r.sweep()
	if len(r.got) != 1 || r.got[0]["choice"] != "approve" {
		t.Errorf("%v %q", r.got, r.last("spaces/2"))
	}
}

// Lines about a person's other requests stand between a question and the plain
// answer to it: they are KARMAX's, and not the next thing said.
func TestAPlainAnswerAmongSeveralRequests(t *testing.T) {
	setup := func(t *testing.T, harmless bool, others int) (*peopleRig, store.PeopleAsk, []store.PeopleAsk) {
		r := newPeopleRig(t)
		r.chat.log = r.db
		var rest []store.PeopleAsk
		for i := 0; i < others; i++ {
			rest = append(rest, r.send(r.message(fmt.Sprintf("other%d", i), "asha@example.com")))
		}
		m := r.message("k1", "asha@example.com")
		m.Harmless = harmless
		return r, r.send(m), rest
	}
	says := func(r *peopleRig, text string) {
		r.chat.says("spaces/2", gchat.Message{Sender: "users/2", Text: text})
	}
	told := func(r *peopleRig, a store.PeopleAsk) bool {
		return strings.Contains(r.last("spaces/2"), "please send: Approve "+a.Code)
	}
	for _, others := range []int{1, 2} { // two and three open requests
		for _, harmless := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d open, harmless %v", others+1, harmless), func(t *testing.T) {
				r, a, rest := setup(t, harmless, others)
				st, kv := watchState{}, map[string]string{}
				for i, o := range rest {
					_, _ = r.p.Close(o.Key, fmt.Sprintf("Done by Lee, %d", i))
					r.sweep()
				}
				up := r.message("up", "asha@example.com")
				up.Text, up.Choices, up.CallbackURL = "New: nothing to do", nil, ""
				r.send(up)
				says(r, "yes")
				r.sweep()
				if harmless && (len(r.got) != 1 || r.row(a.Key).Choice != "approve") {
					t.Errorf("the answer was not taken: %v, told %q", r.got, r.last("spaces/2"))
				}
				if !harmless && (len(r.got) != 0 || !told(r, a)) {
					t.Errorf("no hint: %v, told %q", r.got, r.last("spaces/2"))
				}
				if got := r.watch(st, kv); got != "" {
					t.Errorf("the answer reached the agents: %q", got)
				}
			})
		}
	}

	// It may have been meant for another request: said, never recorded.
	for name, act := range map[string]func(r *peopleRig, o store.PeopleAsk){
		"the other closed after the word": func(r *peopleRig, o store.PeopleAsk) {
			says(r, "yes")
			r.clock = r.clock.Add(time.Second)
			_, _ = r.p.Close(o.Key, "Done by Lee")
		},
		"right after the answer to the other": func(r *peopleRig, o store.PeopleAsk) {
			says(r, "Approve "+o.Code)
			says(r, "yes")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, a, rest := setup(t, true, 1)
			act(r, rest[0])
			r.sweep()
			if r.row(a.Key).AnswerState != "" || !told(r, a) {
				t.Errorf("%+v, told %q", r.row(a.Key), r.last("spaces/2"))
			}
		})
	}

	// An agent's own chat with the person is no line of ours.
	r, a, _ := setup(t, true, 0)
	if _, err := r.db.SendStarts("gchat", "me@example.com", "", "Lunch?", r.clock); err != nil {
		t.Fatal(err)
	}
	r.chat.says("spaces/2", gchat.Message{Sender: me, Text: "Lunch?"})
	says(r, "yes")
	r.sweep()
	if r.row(a.Key).AnswerState != "" {
		t.Errorf("a yes to lunch was recorded: %v", r.got)
	}
}
