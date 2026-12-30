// Package link is the program in a devpod, devpod-link. `serve` is the devpod's
// main process, under a user of its own, and has the values in its memory;
// `attach` joins it to fleetd; the others ask it for a value, or to mask a text.
package link

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
)

const (
	askSocket     = "ask.sock"     // for every user of the devpod
	controlSocket = "control.sock" // for serve's own user alone
	awsConfig     = "aws-config"
	// chatsDir has a file for each user of a chat, by the user's number, with the
	// chat's id. fleetd writes it before anything of the chat runs, and empties it
	// when the chat has ended. A user without one, or with an empty one, gets nothing.
	chatsDir = "chats"

	mostLogin = 64 << 10
	// Without fleetd for this long, serve ends and the devpod with it, also in the
	// middle of a turn: nobody could read its answer, and the devpod would live on
	// with Claude's login in it.
	mostAlone = 30 * time.Minute
	noFleet   = "the devpod has no connection to the fleet now, so nobody can be asked"
)

// request is the first line on a socket. mask is followed by the text, and
// "login set" by the login, each until the writer closes its side.
type request struct {
	Op   string `json:"op"` // get, drop, offer, mask, mask-json, login; attach, login-set
	Kind string `json:"kind,omitempty"`
	Name string `json:"name,omitempty"`
}

// key is one thing that may be held: chat is "" for what all chats may use.
type key struct{ chat, kind, name string }

type server struct {
	dir, self string
	masks     *masks

	mu       sync.Mutex
	held     map[key]*held
	flights  map[key]*flight
	login    []byte
	last     uint64 // the last request's id
	pipe     net.Conn
	client   bool          // one is connected, as fleetd said last
	gone     time.Time     // since when none is
	absent   *time.Timer   // runs then
	wiped    uint64        // the last wipe that this pipe ordered
	alone    *time.Timer   // runs while there is no pipe
	deserted chan struct{} // closed when it is over
	// How far this clock is ahead of fleetd's: the least that a line of this pipe
	// showed, as one that waited in the pipe shows more. nil before the first.
	ahead  *time.Duration
	config string
	// What is given to one chat alone, as far as an offer says so; without a chat.
	single map[key]bool
	// What each chat is offered itself, as fleetd said last: names, never a value.
	offers map[string][]devpods.Offered
}

type held struct {
	access.Reply
	used   map[string]bool // the chats that had it
	expiry *time.Timer
}

// flight is a request that waits for fleetd, and all who wait for it.
type flight struct {
	chat    string // in whose name it is asked
	id      uint64
	done    chan struct{}
	waiting int
	refuse  string // once done, if there is no value
	reply   access.Reply
}

func newServer(dir, self string) *server {
	s := &server{dir: dir, self: self, masks: newMasks(), held: map[key]*held{}, flights: map[key]*flight{}, gone: time.Now()}
	s.away()
	s.deserted = make(chan struct{})
	s.alone = time.AfterFunc(mostAlone, sync.OnceFunc(func() { close(s.deserted) }))
	return s
}

// serve runs until ctx ends, and overwrites everything then.
func (s *server) serve(ctx context.Context) error {
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.wipe()
		clear(s.login)
		s.alone.Stop()
	}()
	s.mu.Lock()
	err := errors.Join(os.MkdirAll(filepath.Join(s.dir, chatsDir), 0o700), s.writeConfig(nil))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	for _, l := range []struct {
		name string
		mode os.FileMode
		do   func(net.Conn, io.Reader, request)
	}{{askSocket, 0o666, s.ask}, {controlSocket, 0o600, s.control}} {
		path := filepath.Join(s.dir, l.name)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		in, err := net.Listen("unix", path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.Chmod(path, l.mode); err != nil {
			return err
		}
		go func() {
			for {
				conn, err := in.Accept()
				if err != nil {
					cancel(fmt.Errorf("%s: %w", l.name, err))
					return
				}
				go func() {
					defer conn.Close()
					q, r, err := readRequest(conn)
					if err != nil {
						return
					}
					defer r.wipe()
					l.do(conn, r, q)
				}()
			}
		}()
	}
	select {
	case <-ctx.Done():
	case <-s.deserted:
		return fmt.Errorf("fleetd was away for %v", mostAlone)
	}
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// readRequest reads the line that a connection starts with. What was read past
// it may have a value in it, and is the first that the reader gives.
func readRequest(conn io.Reader) (request, *ahead, error) {
	var q request
	buf := make([]byte, 4<<10)
	for n := 0; n < len(buf); {
		m, err := conn.Read(buf[n:])
		if i := bytes.IndexByte(buf[n:n+m], '\n'); i >= 0 {
			end := n + i + 1
			r := &ahead{conn: conn, buf: buf[end : n+m]}
			if err := json.Unmarshal(buf[:end], &q); err != nil {
				r.wipe()
				return q, nil, err
			}
			return q, r, nil
		}
		n += m
		if err != nil {
			clear(buf)
			return q, nil, err
		}
	}
	clear(buf)
	return q, nil, errors.New("the request is too long")
}

// ahead gives buf, which it clears as it is taken, and then what conn has.
type ahead struct {
	conn io.Reader
	buf  []byte
}

func (a *ahead) Read(b []byte) (int, error) {
	if len(a.buf) == 0 {
		return a.conn.Read(b)
	}
	n := copy(b, a.buf)
	clear(a.buf[:n])
	a.buf = a.buf[n:]
	return n, nil
}

func (a *ahead) wipe() { clear(a.buf) }

// ask answers the commands in the devpod.
func (s *server) ask(conn net.Conn, r io.Reader, q request) {
	chat := s.chatOf(conn)
	switch q.Op {
	case "get":
		line := access.ReplyLine(0, access.Reply{Refuse: "this user has no chat in the devpod"})
		if chat != "" {
			line = s.get(conn, chat, q.Kind, q.Name)
		}
		_, _ = conn.Write(line)
		clear(line)
	case "drop":
		if chat == "" {
			return
		}
		s.mu.Lock()
		s.forget(key{chat, q.Kind, q.Name})
		s.forget(key{"", q.Kind, q.Name})
		s.mu.Unlock()
		_, _ = fmt.Fprintln(conn, "ok") // only now may the next command ask
	case "offer":
		var offer []devpods.Offered
		s.mu.Lock()
		if chat != "" && s.pipe != nil && s.client {
			offer = s.offers[chat]
		}
		s.mu.Unlock()
		_ = json.NewEncoder(conn).Encode(offer)
	case "login":
		if chat == "" {
			return
		}
		s.mu.Lock()
		login := slices.Clone(s.login)
		s.mu.Unlock()
		_, _ = conn.Write(login)
		clear(login)
	case "mask", "mask-json":
		filter := s.masks.filter
		if q.Op == "mask-json" {
			filter = s.masks.filterJSON
		}
		// Without the last frame, the text is not whole: the other side fails.
		if found, err := filter(frames{conn}, r); err == nil {
			_, _ = conn.Write([]byte{0, 0, 0, 0, byte(min(found, 1))})
		}
	}
}

// frames writes each piece after its length, so that the end is told apart from
// a connection that broke.
type frames struct{ w io.Writer }

func (f frames) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if _, err := f.w.Write(binary.BigEndian.AppendUint32(nil, uint32(len(p)))); err != nil {
		return 0, err
	}
	return f.w.Write(p)
}

// chatOf is the chat of the user at the other end, "" for none. The kernel says
// who that is: a chat cannot name another.
func (s *server) chatOf(conn net.Conn) string {
	uid, ok := peer(conn)
	if !ok {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(s.dir, chatsDir, strconv.Itoa(uid)))
	if id := strings.TrimSpace(string(b)); err == nil && access.IsChat(id) {
		return id
	}
	return ""
}

// get gives the reply to one command as a line, which the caller overwrites.
func (s *server) get(conn net.Conn, chat, kind, name string) []byte {
	refuse := func(why string) []byte { return access.ReplyLine(0, access.Reply{Refuse: why}) }
	if !access.CanBe(kind, name) {
		return refuse("there is no such access")
	}
	left := make(chan struct{}) // the command ended: it reads until then and says nothing
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(left)
	}()
	line, again := s.once(left, key{chat, kind, name}, false)
	if again {
		line, _ = s.once(left, key{chat, kind, name}, true)
	}
	return line
}

// once gives what is held, or asks for it. Chats that want the same at once wait
// for one request, in the name of the first. again says that this one brought
// nothing for k's chat, which must ask in its own name (own): it was refused to
// the other chat, or is for that one alone.
func (s *server) once(left <-chan struct{}, k key, own bool) (line []byte, again bool) {
	refuse := func(why string) []byte { return access.ReplyLine(0, access.Reply{Refuse: why}) }
	all := key{"", k.kind, k.name}
	s.mu.Lock()
	alone := s.single[all] || access.Kinds[k.kind].Own // never from another chat
	own = own || alone
	for _, at := range []key{k, all} {
		if h := s.held[at]; h != nil && time.Now().Before(h.Until) && (at == k || !alone) {
			defer s.mu.Unlock()
			s.uses(h, k)
			return access.ReplyLine(0, h.Reply), false
		}
	}
	at := all
	if own {
		at = k
	}
	f := s.flights[at]
	if f == nil {
		s.last++
		f = &flight{id: s.last, chat: k.chat, done: make(chan struct{})}
		if !s.send(access.Up{ID: f.id, Chat: k.chat, Kind: k.kind, Name: k.name}) {
			s.mu.Unlock()
			return refuse(noFleet), false
		}
		s.flights[at] = f
	}
	f.waiting++
	s.mu.Unlock()

	late := time.NewTimer(devpods.AskWait + 10*time.Second) // fleetd says it before
	defer late.Stop()
	select {
	case <-f.done:
	case <-left:
	case <-late.C:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f.waiting--
	select {
	case <-f.done:
		switch {
		case f.chat != k.chat && s.pipe != nil && (f.refuse != "" || f.reply.Own):
			again = true
		case f.refuse != "":
			line = refuse(f.refuse)
		default:
			line = access.ReplyLine(0, f.reply)
			if h := s.held[all]; h != nil && !f.reply.Own {
				s.uses(h, k)
			}
		}
		if f.waiting == 0 {
			f.reply.Values.Wipe()
		}
		return line, again
	default:
	}
	if f.waiting == 0 && s.flights[at] == f {
		delete(s.flights, at)
		s.send(access.Up{ID: f.id, Cancel: true})
	}
	return refuse("the fleet did not answer"), false
}

// uses tells fleetd when a chat has for the first time what another was given. s.mu is held.
func (s *server) uses(h *held, k key) {
	if !h.used[k.chat] {
		h.used[k.chat] = true
		s.send(access.Up{Shared: true, Chat: k.chat, Kind: k.kind, Name: k.name})
	}
}

// send writes a line to fleetd. s.mu is held.
func (s *server) send(up access.Up) bool {
	if s.pipe == nil {
		return false
	}
	line, _ := json.Marshal(up)
	_ = s.pipe.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := s.pipe.Write(append(line, '\n'))
	return err == nil
}

// control answers serve's own user: fleetd, through docker exec.
func (s *server) control(conn net.Conn, r io.Reader, q request) {
	if !sameUser(conn) {
		return
	}
	switch q.Op {
	case "attach":
		s.attach(conn, r)
	case "login-set":
		login, err := io.ReadAll(io.LimitReader(r, mostLogin+1))
		if err == nil {
			err = s.setLogin(login)
		}
		if err != nil {
			_, _ = fmt.Fprintln(conn, err)
			return
		}
		_, _ = fmt.Fprintln(conn, "ok")
	}
}

// sameUser is beside the socket's mode: what runs in a chat must never be able
// to play fleetd.
func sameUser(conn net.Conn) bool {
	uid, ok := peer(conn)
	return ok && uid == os.Getuid()
}

// peer is the user at the other end of a socket, as the kernel says.
func peer(conn net.Conn) (uid int, ok bool) {
	u, is := conn.(*net.UnixConn)
	if !is {
		return 0, false
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return 0, false
	}
	err = raw.Control(func(fd uintptr) {
		if cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED); err == nil {
			uid, ok = int(cred.Uid), true
		}
	})
	return uid, ok && err == nil
}

// attach reads fleetd's lines until the pipe breaks or another one replaces it.
func (s *server) attach(conn net.Conn, r io.Reader) {
	s.mu.Lock()
	if s.pipe != nil {
		_ = s.pipe.Close()
		s.refuseAll(noFleet)
	}
	s.pipe, s.wiped, s.ahead = conn, 0, nil
	s.alone.Stop()
	s.mu.Unlock()

	// The lines are read here and not by a bufio.Scanner: it moves the start of
	// a line to the front of its buffer and leaves the bytes at the old place.
	// Here every byte that was read is cleared once it is no longer needed.
	buf := make([]byte, access.MostLine)
	// line takes one line; false ends the pipe.
	line := func(b []byte) bool {
		var d access.Down
		err := json.Unmarshal(bytes.TrimSuffix(b, []byte("\r")), &d)
		clear(b)
		if err != nil {
			d.Values.Wipe()
			return false
		}
		s.mu.Lock()
		if s.pipe == conn {
			s.take(d)
		} else {
			d.Values.Wipe()
		}
		s.mu.Unlock()
		return true
	}
	for n, more := 0, true; more; {
		m, err := r.Read(buf[n:])
		n += m
		start := 0
		for more {
			i := bytes.IndexByte(buf[start:n], '\n')
			if i < 0 {
				break
			}
			more = line(buf[start : start+i])
			start += i + 1
		}
		rest := copy(buf, buf[start:n])
		clear(buf[rest:n]) // what was moved, at its old place
		n = rest
		switch {
		case n == len(buf): // a line that is too long; what is read of it goes below
			more = false
		case err != nil:
			if more && n > 0 { // the last line has no end
				line(buf[:n])
			}
			more = false
		}
	}
	clear(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pipe == conn {
		s.pipe = nil
		s.refuseAll(noFleet)
		s.left(time.Now())
		s.alone.Reset(mostAlone)
	}
}

// take does what a line of fleetd says. s.mu is held.
func (s *server) take(d access.Down) {
	if d.State != nil {
		if by := time.Since(d.State.Now); s.ahead == nil || by < *s.ahead {
			s.ahead = &by
		}
		if n := d.State.Wipe; n != 0 && n != s.wiped {
			s.wipe()
			s.wiped = n
			s.send(access.Up{Wiped: n})
		}
		if d.State.Client {
			s.client = true
			if s.absent != nil {
				s.absent.Stop()
				s.absent = nil
			}
		} else {
			s.left(s.here(d.State.Away))
		}
		s.single, s.offers = map[key]bool{}, map[string][]devpods.Offered{}
		for chat, at := range d.State.Each {
			for _, i := range at {
				if i >= 0 && i < len(d.State.Offer) {
					s.offers[chat] = append(s.offers[chat], d.State.Offer[i])
				}
			}
		}
		for _, o := range d.State.Offer {
			if o.Ask {
				s.single[key{"", o.Kind, o.Name}] = true
			}
		}
		for k := range s.held {
			if k.chat != "" && !slices.Contains(d.State.Chats, k.chat) {
				s.forget(k) // that chat has ended
			} else if s.outdated(k, d.State.Each) {
				s.forget(k)
			}
		}
		if err := s.writeConfig(d.State.Offer); err != nil {
			fmt.Fprintln(os.Stderr, "devpod-link:", err)
		}
	}
	for k, f := range s.flights {
		if f.id != d.ID {
			continue
		}
		delete(s.flights, k)
		s.keep(key{f.chat, k.kind, k.name}, f, d.Reply)
		close(f.done)
		return
	}
	d.Values.Wipe() // nobody waits for it any more
}

// outdated says that what is held for a chat was made for another offer than it
// has now: narrower, wider or gone. It is so for a kind that is never shared
// alone. A chat that is not in each has no offer yet, as after a reconnect: that
// changes nothing. s.mu is held.
func (s *server) outdated(k key, each map[string][]int) bool {
	if _, told := each[k.chat]; !told || !access.Kinds[k.kind].Own {
		return false
	}
	return !slices.ContainsFunc(s.offers[k.chat], func(o devpods.Offered) bool {
		return o.Kind == k.kind && o.Name == k.name && maps.Equal(o.Set, s.held[k].Set)
	})
}

// here is a time of fleetd's by this machine's clock. s.mu is held.
func (s *server) here(t time.Time) time.Time {
	if t.IsZero() || s.ahead == nil {
		return t
	}
	return t.Add(*s.ahead)
}

// keep makes a value known to the masks before anybody gets it. k has the chat
// that asked.
func (s *server) keep(k key, f *flight, reply access.Reply) {
	now := time.Now()
	reply.Until = s.here(reply.Until)
	reply.Own = reply.Own || access.Kinds[k.kind].Own
	if most := now.Add(devpods.MostHeld); reply.Until.After(most) {
		reply.Until = most
	}
	switch {
	case reply.Refuse != "":
		f.refuse = reply.Refuse
	case len(reply.Values) == 0 || !reply.Until.After(now):
		f.refuse = "the answer had expired"
	}
	for _, v := range reply.Values {
		if f.refuse == "" && !s.masks.add(v) {
			f.refuse = "the answer could not be masked"
		}
	}
	if f.refuse != "" {
		reply.Values.Wipe()
		return
	}
	f.reply = access.Reply{Values: access.Values{}, Until: reply.Until, Own: reply.Own, Set: reply.Set}
	for name, v := range reply.Values {
		f.reply.Values[name] = slices.Clone(v)
	}
	h := &held{Reply: reply, used: map[string]bool{k.chat: true}}
	if !reply.Own {
		k.chat = ""
	}
	s.forget(k)
	h.expiry = time.AfterFunc(reply.Until.Sub(now), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.held[k] == h {
			s.forget(k)
		}
	})
	s.held[k] = h
	s.away() // the last client may have left while this was on its way
}

// forget overwrites one value. s.mu is held.
func (s *server) forget(k key) {
	if h := s.held[k]; h != nil {
		h.expiry.Stop()
		h.Values.Wipe()
		delete(s.held, k)
	}
}

func (s *server) wipe() {
	for k := range s.held {
		s.forget(k)
	}
}

// left says that no client is connected since then. The line that says so may
// have waited in the pipe. A time that has not come yet counts as now. s.mu is held.
func (s *server) left(since time.Time) {
	if now := time.Now(); since.IsZero() || since.After(now) {
		since = now
	}
	if s.client || since.Before(s.gone) {
		s.gone = since
	}
	s.client = false
	s.away()
}

// away has all wiped when no client was connected for devpods.WipeAfter. The
// timer is serve's own: it needs neither fleetd nor the pipe. s.mu is held.
func (s *server) away() {
	if s.client {
		return
	}
	if s.absent != nil {
		s.absent.Stop()
		s.absent = nil
	}
	in := time.Until(s.gone.Add(devpods.WipeAfter))
	if in <= 0 {
		s.wipe()
		return
	}
	var t *time.Timer
	t = time.AfterFunc(in, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.absent == t {
			s.absent = nil
			s.wipe()
		}
	})
	s.absent = t
}

func (s *server) refuseAll(why string) {
	for k, f := range s.flights {
		delete(s.flights, k)
		f.refuse = why
		close(f.done)
	}
}

// writeConfig writes a section for each AWS profile that is offered. No value is
// in it: each names the command that asks for one.
func (s *server) writeConfig(offer []devpods.Offered) error {
	var b strings.Builder
	b.WriteString("# Written by devpod-link: the profiles that the person offers to their chats.\n")
	for _, o := range offer {
		if o.Kind != devpods.AWS {
			continue
		}
		section := "profile " + o.Name
		if o.Name == "default" {
			section = o.Name
		}
		fmt.Fprintf(&b, "\n[%s]\ncredential_process = %s aws %s\n", section, s.self, o.Name)
		for _, k := range access.Kinds[o.Kind].Set {
			if v := o.Set[k]; v != "" {
				fmt.Fprintf(&b, "%s = %s\n", k, v)
			}
		}
	}
	if b.String() == s.config {
		return nil
	}
	path := filepath.Join(s.dir, awsConfig)
	if err := os.WriteFile(path+".new", []byte(b.String()), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(path+".new", 0o644); err != nil { // whatever the umask
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	s.config = b.String()
	return nil
}

var secretField = regexp.MustCompile(`(?i)token|secret|key|password`)

// setLogin replaces the login that Claude runs on. It is not wiped with the
// person's access. One in which nothing is found to mask is not taken.
func (s *server) setLogin(login []byte) error {
	if len(login) > mostLogin {
		return errors.New("the login is too long")
	}
	var secrets []string
	var parsed any
	if json.Unmarshal(login, &parsed) == nil {
		secrets = findSecrets("", parsed, nil)
	} else if bare := strings.TrimSpace(string(login)); len(bare) >= least && !strings.ContainsAny(bare, " \t\r\n\"\\") {
		secrets = []string{bare}
	}
	if len(secrets) == 0 {
		return errors.New("no token was found in the login, so it could not be masked")
	}
	for _, v := range secrets {
		s.masks.add([]byte(v))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.login)
	s.login = login
	return nil
}

// findSecrets gives the strings of a login that are secret by their name or
// their length.
func findSecrets(name string, v any, found []string) []string {
	switch v := v.(type) {
	case map[string]any:
		for k, in := range v {
			found = findSecrets(k, in, found)
		}
	case []any:
		for _, in := range v {
			found = findSecrets(name, in, found)
		}
	case string:
		if len(v) >= 40 || len(v) >= least && secretField.MatchString(name) {
			found = append(found, v)
		}
	}
	return found
}
