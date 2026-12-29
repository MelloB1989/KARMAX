// Package link is the program in a devpod, devpod-link. `serve` is the devpod's
// main process, under a user of its own, and has the values in its memory;
// `attach` joins it to fleetd; the others ask it for a value, or to mask a text.
package link

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	Op   string `json:"op"` // get, drop, mask, mask-json, login; attach, login-set
	Kind string `json:"kind,omitempty"`
	Name string `json:"name,omitempty"`
}

type key struct{ kind, name string }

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
}

type held struct {
	access.Reply
	expiry *time.Timer
}

// flight is a request that waits for fleetd, and all who wait for it.
type flight struct {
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
	err := s.writeConfig(nil)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	for _, l := range []struct {
		name string
		mode os.FileMode
		do   func(net.Conn, *bufio.Reader, request)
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
					r := bufio.NewReaderSize(conn, 4<<10)
					line, err := r.ReadSlice('\n')
					var q request
					if err != nil || json.Unmarshal(line, &q) != nil {
						return
					}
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

// ask answers the commands in the devpod.
func (s *server) ask(conn net.Conn, r *bufio.Reader, q request) {
	switch q.Op {
	case "get":
		line := s.get(conn, key{q.Kind, q.Name})
		_, _ = conn.Write(line)
		clear(line)
	case "drop":
		s.mu.Lock()
		s.forget(key{q.Kind, q.Name})
		s.mu.Unlock()
		_, _ = fmt.Fprintln(conn, "ok") // only now may the next command ask
	case "login":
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

// get gives the reply to one command as a line, which the caller overwrites.
func (s *server) get(conn net.Conn, k key) []byte {
	refuse := func(why string) []byte { return access.ReplyLine(0, access.Reply{Refuse: why}) }
	if !access.CanBe(k.kind, k.name) {
		return refuse("there is no such access")
	}
	s.mu.Lock()
	if h := s.held[k]; h != nil && time.Now().Before(h.Until) {
		defer s.mu.Unlock()
		return access.ReplyLine(0, h.Reply)
	}
	f := s.flights[k]
	if f == nil {
		s.last++
		f = &flight{id: s.last, done: make(chan struct{})}
		if !s.send(access.Up{ID: f.id, Kind: k.kind, Name: k.name}) {
			s.mu.Unlock()
			return refuse(noFleet)
		}
		s.flights[k] = f
	}
	f.waiting++
	s.mu.Unlock()

	left := make(chan struct{}) // the command ended: it reads until then and says nothing
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(left)
	}()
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
		var line []byte
		if f.refuse != "" {
			line = refuse(f.refuse)
		} else {
			line = access.ReplyLine(0, f.reply)
		}
		if f.waiting == 0 {
			f.reply.Values.Wipe()
		}
		return line
	default:
	}
	if f.waiting == 0 {
		delete(s.flights, k)
		s.send(access.Up{ID: f.id, Cancel: true})
	}
	return refuse("the fleet did not answer")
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
func (s *server) control(conn net.Conn, r *bufio.Reader, q request) {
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

// sameUser is beside the socket's mode: what runs in the chat must never be able
// to play fleetd.
func sameUser(conn net.Conn) bool {
	u, ok := conn.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return false
	}
	same := false
	err = raw.Control(func(fd uintptr) {
		cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		same = err == nil && int(cred.Uid) == os.Getuid()
	})
	return err == nil && same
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

	buf := make([]byte, access.MostLine)
	lines := bufio.NewScanner(r)
	lines.Buffer(buf, len(buf))
	for lines.Scan() {
		var d access.Down
		err := json.Unmarshal(lines.Bytes(), &d)
		clear(lines.Bytes())
		if err != nil {
			d.Values.Wipe()
			break
		}
		s.mu.Lock()
		if s.pipe == conn {
			s.take(d)
		} else {
			d.Values.Wipe()
		}
		s.mu.Unlock()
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
		if err := s.writeConfig(d.State.Offer); err != nil {
			fmt.Fprintln(os.Stderr, "devpod-link:", err)
		}
	}
	for k, f := range s.flights {
		if f.id != d.ID {
			continue
		}
		delete(s.flights, k)
		s.keep(k, f, d.Reply)
		close(f.done)
		return
	}
	d.Values.Wipe() // nobody waits for it any more
}

// here is a time of fleetd's by this machine's clock. s.mu is held.
func (s *server) here(t time.Time) time.Time {
	if t.IsZero() || s.ahead == nil {
		return t
	}
	return t.Add(*s.ahead)
}

// keep makes a value known to the masks before anybody gets it.
func (s *server) keep(k key, f *flight, reply access.Reply) {
	now := time.Now()
	reply.Until = s.here(reply.Until)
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
	f.reply = access.Reply{Values: access.Values{}, Until: reply.Until}
	for name, v := range reply.Values {
		f.reply.Values[name] = slices.Clone(v)
	}
	s.forget(k)
	h := &held{Reply: reply}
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
	b.WriteString("# Written by devpod-link: the profiles that the person offers to this chat.\n")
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
