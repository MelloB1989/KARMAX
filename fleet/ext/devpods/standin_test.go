package devpods

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const theChat = "agent-0123456789abcdef01234567"

// standIn is fleetd as docs/DEVPODS.md has it, for one chat, with lines that break where a test says.
type standIn struct {
	*httptest.Server
	t *testing.T

	mu       sync.Mutex
	state    string
	status   string
	newest   string            // the sum of the newest backup
	backups  map[string]string // by sum
	streams  map[int]*line
	nextLine int
	log      []sent // what a stream has after a cursor
	offer    Offer
	open     []Ask
	answers  map[string][]Answer // those that counted, by request
	ended    map[string]bool
	seen     map[string]string // a message's or a start's id, and its text
	said     []string
	fresh    []bool
	did      []string // METHOD path, in order
	put      []string // backups that were put
	cuts     map[string]int
	hold     chan struct{} // the streams write nothing until it is closed
	atOffer  func()        // done before an offer is answered, with mu held
}

type sent struct{ name, data string }

type line struct {
	access bool
	out    chan string // ready to be written; "" cuts
}

func newStandIn(t *testing.T) *standIn {
	s := &standIn{t: t, state: Running, status: "idle", backups: map[string]string{}, streams: map[int]*line{},
		answers: map[string][]Answer{}, ended: map[string]bool{}, seen: map[string]string{}, cuts: map[string]int{}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	return s
}

// cut breaks the next n of a kind of request: before it did anything, or after, when its answer is lost.
func (s *standIn) cut(what string, n int) { s.mu.Lock(); defer s.mu.Unlock(); s.cuts[what] = n }

func (s *standIn) broken(what string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cuts[what] == 0 {
		return false
	}
	s.cuts[what]--
	return true
}

func event(id, name, data string) string {
	if id != "" {
		id = "id: " + id + "\n"
	}
	return id + "event: " + name + "\ndata: " + data + "\n\n"
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

// all sends to every stream, or to those with access. The caller holds mu.
func (s *standIn) all(access bool, e string) {
	for _, l := range s.streams {
		if !access || l.access {
			l.out <- e
		}
	}
}

// say puts an event in the log and into the streams; cut: only its first half, and then the line breaks.
func (s *standIn) say(name string, data any, cut bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, sent{name, js(data)})
	e := event(fmt.Sprint(len(s.log)), name, js(data))
	if cut {
		s.all(false, e[:len(e)/2])
		s.all(false, "")
		return
	}
	s.all(false, e)
}

func (s *standIn) cutStreams() { s.mu.Lock(); defer s.mu.Unlock(); s.all(false, "") }

func (s *standIn) statusEvent() string {
	st := State{State: s.state}
	if s.state == Lost {
		st.Backup = s.newest
	}
	return event("", "status", js(Status{Status: s.status, Devpod: &st}))
}

func (s *standIn) become(state, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state, s.status = state, status
	s.all(false, s.statusEvent())
}

func (s *standIn) ask(id, kind, name string, cut bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := Ask{ID: id, Kind: kind, Name: name, Time: time.Now(), Until: time.Now().Add(AskWait)}
	for _, o := range s.offer.Access {
		if o.Kind == kind && o.Name == name {
			a.Set = o.Set
		}
	}
	s.open = append(s.open, a)
	e := event("", EventAccess, js(a))
	if cut {
		s.all(true, e[:len(e)/2])
		s.all(true, "")
		return
	}
	s.all(true, e)
}

// close ends a request. The caller holds mu.
func (s *standIn) close(id, how string) {
	s.open = slices.DeleteFunc(s.open, func(a Ask) bool { return a.ID == id })
	s.ended[id] = true
	s.all(true, event("", EventAccessOver, js(Over{id, how})))
}

func (s *standIn) backup(sum, content string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.newest, s.backups[sum] = sum, content
	s.all(true, event("", EventBackup, js(Backup{Sum: sum, Time: time.Now()})))
}

func (s *standIn) count(prefix string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.did {
		if strings.HasPrefix(d, prefix) {
			n++
		}
	}
	return n
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, why string) {
		w.WriteHeader(code)
		io.WriteString(w, js(map[string]string{"error": why}))
	}
	path := strings.TrimPrefix(r.URL.Path, pathChats)
	path = strings.TrimPrefix(path, "/"+theChat)
	what := r.Method + " " + path
	if strings.HasPrefix(path, PathAccess+"/") {
		what = "POST answer"
	}
	s.mu.Lock()
	s.did = append(s.did, what)
	s.mu.Unlock()
	if s.broken("before " + what) {
		panic(http.ErrAbortHandler)
	}
	after := func() {
		if s.broken("after " + what) {
			panic(http.ErrAbortHandler)
		}
	}
	session := func() string {
		st := State{State: s.state}
		if s.state == Lost {
			st.Backup = s.newest
		}
		return js(Session{ID: theChat, Status: s.status, Devpod: &st})
	}
	body := func(v any) bool {
		if err := json.NewDecoder(r.Body).Decode(v); err != nil {
			fail(400, "no JSON")
			return false
		}
		return true
	}
	switch what {
	case "POST ": // start
		var in struct{ Profile, ID, Text string }
		if !body(&in) {
			return
		}
		s.mu.Lock()
		if _, ok := s.seen[in.ID]; !ok {
			s.said = append(s.said, "start "+in.Profile+" "+in.Text)
		}
		s.seen[in.ID] = in.Text
		out := session()
		s.mu.Unlock()
		after()
		io.WriteString(w, out)
	case "GET ":
		s.mu.Lock()
		defer s.mu.Unlock()
		io.WriteString(w, session())
	case "POST /messages":
		var in struct {
			Text, ID string
			Fresh    bool
		}
		if !body(&in) {
			return
		}
		s.mu.Lock()
		if _, ok := s.seen[in.ID]; !ok {
			s.said, s.fresh = append(s.said, in.Text), append(s.fresh, in.Fresh)
		}
		s.seen[in.ID] = in.Text
		s.mu.Unlock()
		after()
		io.WriteString(w, `{"ok":true,"message":"1"}`)
	case "GET /stream":
		s.stream(w, r)
	case "PUT /access":
		var o Offer
		if !body(&o) {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.client() {
			fail(409, "no stream with access=1 is open")
			return
		}
		s.offer = o
		if s.atOffer != nil {
			s.atOffer()
		}
		io.WriteString(w, js(Access{Client: true, Offer: o, Open: s.open}))
	case "DELETE /access":
		io.WriteString(w, `{"how":"wiped"}`)
	case "POST answer":
		var a Answer
		if !body(&a) {
			return
		}
		id := strings.TrimPrefix(path, PathAccess+"/")
		code, why := s.take(id, a)
		if code != 0 {
			fail(code, why)
			return
		}
		after()
		io.WriteString(w, `{"ok":true}`)
	case "GET /backup":
		s.mu.Lock()
		sum := s.newest
		content, ok := s.backups[sum]
		s.mu.Unlock()
		if !ok {
			fail(409, "there is none yet")
			return
		}
		if r.Header.Get("If-None-Match") == `"`+sum+`"` {
			w.WriteHeader(304)
			return
		}
		w.Header().Set("ETag", `"`+sum+`"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		if s.broken("half GET /backup") {
			io.WriteString(w, content[:len(content)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		io.WriteString(w, content)
	case "PUT /backup":
		if s.broken("half PUT /backup") {
			io.CopyN(io.Discard, r.Body, r.ContentLength/2)
			panic(http.ErrAbortHandler)
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.state != Lost {
			s.mu.Unlock()
			fail(409, "the devpod is not gone")
			return
		}
		s.put = append(s.put, string(b))
		s.mu.Unlock()
		s.become(Starting, s.status)
		after()
		io.WriteString(w, `{"ok":true}`)
	default:
		fail(404, "no such session")
	}
}

func (s *standIn) client() bool {
	for _, l := range s.streams {
		if l.access {
			return true
		}
	}
	return false
}

func (s *standIn) take(id string, a Answer) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.open, func(x Ask) bool { return x.ID == id })
	switch {
	case !s.client():
		return 403, "this login has no stream with access=1 open on this chat"
	case i < 0:
		return 409, "it was answered already, is too late, or the devpod asks no more"
	}
	if a.Refuse != "" {
		if len(a.Refuse) > 200 || strings.ContainsAny(a.Refuse, "\r\n") {
			return 400, "refuse is one line of 200 bytes"
		}
		s.answers[id] = append(s.answers[id], a)
		s.close(id, Refused)
		return 0, ""
	}
	want := []string{"token"}
	if s.open[i].Kind == AWS {
		want = []string{"access_key_id", "secret_access_key", "session_token"}
		if a.Expires == nil {
			return 400, "an AWS key that does not expire is not taken"
		}
	}
	for _, k := range want {
		if a.Values[k] == "" {
			return 400, "no " + k
		}
	}
	if len(a.Values) != len(want) || a.Expires != nil && !a.Expires.After(time.Now()) {
		return 400, "other values than the kind has, or it has expired"
	}
	s.answers[id] = append(s.answers[id], a)
	s.close(id, Answered)
	return 0, ""
}

func (s *standIn) stream(w http.ResponseWriter, r *http.Request) {
	l := &line{access: r.URL.Query().Get("access") == "1", out: make(chan string, 1000)}
	from := 0
	fmt.Sscan(r.URL.Query().Get("after"), &from)
	s.mu.Lock()
	l.out <- s.statusEvent()
	for i, e := range s.log[from:] {
		l.out <- event(fmt.Sprint(from+i+1), e.name, e.data)
	}
	if l.access {
		for _, a := range s.open {
			l.out <- event("", EventAccess, js(a))
		}
		if s.newest != "" && s.state == Running {
			l.out <- event("", EventBackup, js(Backup{Sum: s.newest}))
		}
	}
	s.nextLine++
	n := s.nextLine
	s.streams[n] = l
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.streams, n)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.(http.Flusher).Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-l.out:
			if e == "" {
				panic(http.ErrAbortHandler)
			}
			s.mu.Lock()
			hold := s.hold
			s.mu.Unlock()
			if hold != nil {
				select {
				case <-hold:
				case <-r.Context().Done():
					return
				}
			}
			io.WriteString(w, e)
			w.(http.Flusher).Flush()
		}
	}
}

// person is one client with its stream open.
type person struct {
	*Chat
	mu     sync.Mutex
	events []Event
	over   chan error
	stop   context.CancelFunc
}

func (s *standIn) person(o Options) *person {
	s.t.Helper()
	if o.Chat == "" {
		o.Chat = theChat
	}
	c := &Client{Base: s.URL, HTTP: &http.Client{Transport: &http.Transport{}}}
	h, err := c.Open(s.t.Context(), o)
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(s.t.Context())
	p := &person{Chat: h, over: make(chan error, 1), stop: stop}
	before := s.offers()
	go func() {
		p.over <- h.Stream(ctx, func(e Event) { p.mu.Lock(); p.events = append(p.events, e); p.mu.Unlock() })
	}()
	s.wait("the offer", func() bool { return s.offers() > before })
	return p
}

func (s *standIn) offers() int { return s.count("PUT /access") }

func (p *person) got(name string) (out []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.events {
		if e.Name == name {
			out = append(out, string(e.Data))
		}
	}
	return out
}

func (s *standIn) wait(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(15 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatalf("waited in vain for %s", what)
		}
	}
}

func (s *standIn) answered(id string) Answer {
	s.t.Helper()
	s.wait("an answer to "+id, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.answers[id]) > 0 })
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.answers[id]); n != 1 {
		s.t.Fatalf("%d answers to %s", n, id)
	}
	return s.answers[id][0]
}
