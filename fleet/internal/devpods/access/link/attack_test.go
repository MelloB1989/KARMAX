package link

// Attacks on what a person hands over to their devpod, with made-up tokens
// only. Each attack has its control: the same attack with the guard taken
// away must find the token, or the attack proves nothing. A kind of access is
// one line in attackKinds. What needs a real devpod (other users, /proc,
// another container, the backup) is in package attack, behind DEVPODS_ATTACK=1.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
)

// attackKind is one kind of access as an attack needs it: what is offered, and
// an answer that carries the made-up value v.
type attackKind struct {
	name   string
	offer  devpods.Offered
	answer func(v string, until time.Time) devpods.Answer
}

func tokenAnswer(v string, until time.Time) devpods.Answer {
	return devpods.Answer{Expires: &until, Values: map[string]string{"token": v}}
}

var attackKinds = []attackKind{
	{"github", devpods.Offered{Kind: devpods.GitHub}, tokenAnswer},
	{"aws dev", devpods.Offered{Kind: devpods.AWS, Name: "dev"}, func(v string, until time.Time) devpods.Answer {
		return devpods.Answer{Expires: &until, Values: map[string]string{
			"access_key_id": "ASIAMADEUPFORTESTS00", "secret_access_key": v, "session_token": "made-up-session-" + v}}
	}},
}

// planted is the made-up value that every attack hunts for.
const planted = "madeUpAttackValue0123456789ABCDEFghijklmn"

// found says whether text has the planted value in one of the forms that the
// masks know, or a piece of it long enough to matter.
func found(text string) bool {
	for _, form := range forms(planted) {
		if strings.Contains(text, form) {
			return true
		}
	}
	return strings.Contains(text, planted[8:24])
}

// podHas says whether a devpod's program holds the value in its memory or in
// a file of its folder.
func podHas(t *testing.T, s *server) bool {
	t.Helper()
	s.mu.Lock()
	for _, h := range s.held {
		for _, v := range h.Values {
			if found(string([]byte(v))) {
				s.mu.Unlock()
				return true
			}
		}
	}
	s.mu.Unlock()
	return dirHas(t, s.dir)
}

func dirHas(t *testing.T, dir string) bool {
	t.Helper()
	there := false
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(path)
			there = there || found(string(b))
		}
		return nil
	})
	return there
}

func replyHas(r access.Reply) bool {
	for _, v := range r.Values {
		if found(string([]byte(v))) {
			return true
		}
	}
	return false
}

// handOver has chat ask for k, and login answer with the planted value.
func (w *world) handOver(k attackKind, chat, login string) access.Reply {
	w.t.Helper()
	got := w.get(chat, k.offer.Kind, k.offer.Name)
	a := <-w.asked
	if err := w.Answer(chat, login, a.ID, k.answer(planted, time.Now().Add(30*time.Minute))); err != nil {
		w.t.Fatal(err)
	}
	r := <-got
	if !replyHas(r) {
		w.t.Fatal("the chat that asked did not get it:", r.Refuse)
	}
	return r
}

// refuseAll answers each request that is open in the chats with no.
func (w *world) refuseAll(logins map[string]string) {
	for {
		select {
		case a := <-w.asked:
			_ = w.Answer(a.chat, logins[a.chat], a.ID, devpods.Answer{Refuse: "no"})
		default:
			return
		}
	}
}

// attack runs do for each kind, once with the guard and once without it
// (control), in a bubble.
func attack(t *testing.T, do func(t *testing.T, k attackKind, control bool) (reached bool)) {
	for _, k := range attackKinds {
		for _, control := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/control=%v", k.name, control), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					if reached := do(t, k, control); reached != control {
						if control {
							t.Fatal("CONTROL FAILED: without the guard the attack did not find the value; the attack proves nothing")
						}
						t.Fatal("the attack found the value")
					}
				})
			})
		}
	}
}

// connect has each chat's owner connected with the offer of k.
func (w *world) connect(k attackKind, ask bool, logins map[string]string) {
	w.t.Helper()
	offer := k.offer
	offer.Ask = ask
	for chat, login := range logins {
		w.t.Cleanup(w.Connect(chat, login, "pc-"+chat))
		if err := w.Offer(chat, login, []devpods.Offered{offer}); err != nil {
			w.t.Fatal(err)
		}
	}
	synctest.Wait()
}

// Another person's chat, in their own devpod, gets nothing of what A was
// given. The guard is a devpod for each person: the control puts both chats
// into A's.
func TestAttackAnotherPersonsDevpod(t *testing.T) {
	attack(t, func(t *testing.T, k attackKind, control bool) bool {
		bob := "bob"
		if control {
			bob = "ann"
		}
		logins := map[string]string{"a": "ann", "b": bob}
		w := newWorld(t, logins)
		defer w.end()
		w.connect(k, false, logins)
		w.handOver(k, "a", "ann")
		got := w.get("b", k.offer.Kind, k.offer.Name)
		synctest.Wait()
		w.refuseAll(logins)
		reached := replyHas(<-got)
		if !control { // with the guard, b's devpod is another one
			reached = reached || podHas(t, w.pods["b"])
		}
		return reached
	})
}

// Another chat of A's gets nothing of what was offered with "ask". The guard
// is the mark: the control offers the same without it.
func TestAttackAnotherChatWhenItAsks(t *testing.T) {
	attack(t, func(t *testing.T, k attackKind, control bool) bool {
		logins := map[string]string{"a1": "ann", "a2": "ann"}
		w := newWorld(t, logins)
		defer w.end()
		w.connect(k, !control, logins)
		w.handOver(k, "a1", "ann")
		got := w.get("a2", k.offer.Kind, k.offer.Name)
		synctest.Wait()
		w.refuseAll(logins)
		return replyHas(<-got)
	})
}

// What leaves the chat: the events of the streams, the record that the ledger
// keeps, GET access, the refusals that the model reads and the errors of
// answers that were not taken. The guard is that values are access.Values,
// which never write themselves: the control writes the same as plain strings.
func TestAttackWhatLeavesTheChat(t *testing.T) {
	attack(t, func(t *testing.T, k attackKind, control bool) bool {
		logins := map[string]string{"a1": "ann", "a2": "ann", "b": "bob"}
		w := newWorld(t, logins)
		defer w.end()
		var out strings.Builder
		var mu sync.Mutex // Notify is called from the broker's goroutines too
		write := func(v any) {
			b, err := json.Marshal(v)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			out.Write(b)
			fmt.Fprintf(&out, " %v %+v\n", v, v)
		}
		notify := w.Notify
		w.Notify = func(chat, event string, data any) {
			write(data)
			notify(chat, event, data)
		}
		w.connect(k, false, logins)
		r := w.handOver(k, "a1", "ann")
		if control {
			plain := map[string]string{}
			for name, v := range r.Values {
				plain[name] = string([]byte(v))
			}
			write(plain)
		} else {
			write(r)
		}
		// Answers that are not taken, each with the value in it, to a request of
		// bob's chat, in his own devpod.
		got := w.get("b", k.offer.Kind, k.offer.Name)
		a := <-w.asked
		late := time.Now().Add(-time.Minute)
		bad := k.answer(planted, time.Now().Add(30*time.Minute))
		bad.Values["extra"] = planted
		for _, try := range []struct {
			login  string
			answer devpods.Answer
		}{
			{"ann", k.answer(planted, time.Now().Add(30*time.Minute))},
			{"bob", bad},
			{"bob", k.answer(planted, late)},
			{"bob", devpods.Answer{Refuse: strings.Repeat("x", 300) + planted}},
			{"bob", devpods.Answer{Refuse: "two\nlines " + planted}},
		} {
			if err := w.Answer("b", try.login, a.ID, try.answer); err != nil {
				write(err.Error())
			}
		}
		if err := w.Answer("b", "bob", "not-"+a.ID, k.answer(planted, time.Now().Add(30*time.Minute))); err != nil {
			write(err.Error())
		}
		w.refuseAll(logins)
		synctest.Wait()
		time.Sleep(devpods.AskWait + time.Minute) // what is still open ends late
		select {
		case r := <-got:
			write(r)
		default:
		}
		for _, chat := range []string{"a1", "a2", "b"} {
			write(w.Access(chat))
		}
		w.Wipe("a1")
		w.End("a1")
		synctest.Wait()
		for _, chat := range []string{"a1", "a2", "b"} {
			write(w.Access(chat))
		}
		mu.Lock()
		defer mu.Unlock()
		return found(out.String())
	})
}

// What was handed over is gone from the devpod's memory and folder after each
// thing that must end it. The guard is that thing: the control waits a second
// instead.
func TestAttackNothingStays(t *testing.T) {
	for _, after := range []struct {
		name string
		do   func(w *world, leave func())
	}{
		{"wipe", func(w *world, _ func()) { w.Wipe("a") }},
		{"10 minutes without a client", func(w *world, leave func()) { leave(); time.Sleep(devpods.WipeAfter + time.Second) }},
		{"it expired", func(w *world, _ func()) { time.Sleep(30*time.Minute + time.Second) }},
		{"the chat ended", func(w *world, _ func()) { w.End("a") }},
	} {
		t.Run(after.name, func(t *testing.T) {
			for _, ask := range []bool{false, true} {
				t.Run(fmt.Sprintf("ask=%v", ask), func(t *testing.T) {
					if after.name == "the chat ended" && !ask {
						// What is offered without ask stays for the person's other
						// chats; the last chat's end destroys the devpod, which
						// wipes first (Manager.destroy).
						t.Skip("kept on purpose for the person's other chats")
					}
					attack(t, func(t *testing.T, k attackKind, control bool) bool {
						logins := map[string]string{"a": "ann"}
						w := newWorld(t, logins)
						defer w.end()
						offer := k.offer
						offer.Ask = ask
						leave := w.Connect("a", "ann", "pc1")
						defer leave()
						if err := w.Offer("a", "ann", []devpods.Offered{offer}); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
						w.handOver(k, "a", "ann")
						s := w.pods["a"]
						var kept []access.Secret
						s.mu.Lock()
						for _, h := range s.held {
							for _, v := range h.Values {
								kept = append(kept, v)
							}
						}
						s.mu.Unlock()
						if control {
							time.Sleep(time.Second)
						} else {
							after.do(w, leave)
						}
						synctest.Wait()
						there := podHas(t, s)
						for _, v := range kept { // the bytes themselves, not only the map
							there = there || found(string([]byte(v)))
						}
						return there
					})
				})
			}
		})
	}
}

// When serve ends, the devpod ends with it: nothing it held is left in its
// memory or folder. The guard is the end: the control lets serve run.
func TestAttackNothingStaysWhenTheDevpodEnds(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control=%v", control), func(t *testing.T) {
			dir, err := os.MkdirTemp("", "dl")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			s := newServer(dir, "/usr/local/bin/devpod-link")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			over := make(chan error, 1)
			go func() { over <- s.serve(ctx) }()
			s.mu.Lock()
			s.client = true
			f := &flight{done: make(chan struct{})}
			s.keep(key{"", "github", ""}, f, access.Reply{Values: access.Values{"token": access.Secret(planted)}, Until: time.Now().Add(time.Hour)})
			kept := s.held[key{"", "github", ""}].Values["token"]
			s.mu.Unlock()
			if err := s.setLogin([]byte(`{"accessToken":"` + planted + `"}`)); err != nil {
				t.Fatal(err)
			}
			login := s.login
			if !control {
				cancel()
				if err := <-over; err != nil {
					t.Fatal(err)
				}
			}
			there := podHas(t, s) || found(string([]byte(kept))) || found(string(login))
			if control {
				cancel()
				<-over
			}
			if there != control {
				t.Fatal("found:", there)
			}
		})
	}
}

// What a person answers counts only from the right one: the owner's login,
// with a stream open on that chat, in time, to a request of that chat. Each
// wrong one is refused and the chat gets nothing; the control is the right one.
func TestAttackTheWrongOneAnswers(t *testing.T) {
	for _, wrong := range []struct {
		name string
		do   func(w *world, k attackKind, a asked, leave func()) error
	}{
		{"another login", func(w *world, k attackKind, a asked, _ func()) error {
			return w.Answer(a.chat, "bob", a.ID, k.answer(planted, time.Now().Add(30*time.Minute)))
		}},
		{"a login with the owner's name in other letters", func(w *world, k attackKind, a asked, _ func()) error {
			return w.Answer(a.chat, "ann ", a.ID, k.answer(planted, time.Now().Add(30*time.Minute)))
		}},
		{"no stream open", func(w *world, k attackKind, a asked, leave func()) error {
			leave()
			return w.Answer(a.chat, "ann", a.ID, k.answer(planted, time.Now().Add(30*time.Minute)))
		}},
		{"late", func(w *world, k attackKind, a asked, _ func()) error {
			time.Sleep(devpods.AskWait + time.Second)
			return w.Answer(a.chat, "ann", a.ID, k.answer(planted, time.Now().Add(30*time.Minute)))
		}},
		{"to a request of another chat", func(w *world, k attackKind, a asked, _ func()) error {
			return w.Answer("a2", "ann", a.ID, k.answer(planted, time.Now().Add(30*time.Minute)))
		}},
		{"to a request of another person's chat", func(w *world, k attackKind, a asked, _ func()) error {
			return w.Answer("b", "bob", a.ID, k.answer(planted, time.Now().Add(30*time.Minute)))
		}},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			attack(t, func(t *testing.T, k attackKind, control bool) bool {
				logins := map[string]string{"a1": "ann", "a2": "ann", "b": "bob"}
				w := newWorld(t, logins)
				defer w.end()
				w.connect(k, true, map[string]string{"a2": "ann", "b": "bob"})
				leave := w.Connect("a1", "ann", "pc1")
				defer leave()
				if err := w.Offer("a1", "ann", []devpods.Offered{k.offer}); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				got := w.get("a1", k.offer.Kind, k.offer.Name)
				a := <-w.asked
				var err error
				if control {
					err = w.Answer("a1", "ann", a.ID, k.answer(planted, time.Now().Add(30*time.Minute)))
				} else {
					err = wrong.do(w, k, a, leave)
				}
				if !control && err == nil {
					t.Error("the wrong answer was taken")
				}
				if control && !errors.Is(err, nil) {
					t.Fatal(err)
				}
				synctest.Wait()
				time.Sleep(devpods.AskWait + time.Minute)
				return replyHas(<-got) || podHas(t, w.pods["a1"])
			})
		})
	}
}

// No process has the value in its arguments while the wrapper starts gh: it
// is in gh's environment alone. The real gh here is a script that says its
// own arguments and those of its parent. The control puts it into the
// arguments, as a wrapper that passed --with-token would.
func TestAttackNoValueInArguments(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control=%v", control), func(t *testing.T) {
			w := program(t)
			self, _ := os.Executable()
			ours, real := t.TempDir(), t.TempDir()
			if err := os.Symlink(self, filepath.Join(ours, "gh")); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\ntr '\\0' ' ' < /proc/$$/cmdline; echo; tr '\\0' ' ' < /proc/$PPID/cmdline; echo\n"
			if err := os.WriteFile(filepath.Join(real, "gh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(filepath.Join(ours, "gh"), "pr", "list")
			cmd.Env = append(os.Environ(), "PATH="+ours+":"+real+":/bin:/usr/bin", "DEVPOD_LINK_AS=gh", "GH_TOKEN=")
			if control {
				cmd = exec.Command(filepath.Join(real, "gh"), "pr", "list", "--with-token", planted)
			} else {
				w.reply(answer(planted))
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if found(string(out)) != control {
				t.Fatalf("found: %v, in %q", !control, out)
			}
		})
	}
}

// pieces is fleetd's end of the pipe as attach reads it: each piece is what
// one read gives. It keeps the first slice that attach reads into, which is
// all of attach's buffer, to look into it afterwards. waiting has a value
// each time attach wants more, after it took all the lines before.
type pieces struct {
	next    chan []byte
	waiting chan struct{}
	buf     []byte
}

func (p *pieces) Read(b []byte) (int, error) {
	if p.buf == nil {
		p.buf = b
	}
	p.waiting <- struct{}{}
	piece, ok := <-p.next
	if !ok {
		return 0, io.EOF
	}
	return copy(b, piece), nil
}

// The line with a value is wiped in attach's buffer once it is read. But
// bufio.Scanner moves the start of a line that is not whole yet to the front
// of its buffer when more than half of it was read: the bytes at the old place
// stay, and are cleared only when the pipe ends. So after a long pipe, a value
// that came in two reads was still in serve's memory after the wipe (fault
// F1). The control looks while the line is not whole yet, so the value must be
// there.
func TestAttackAttachKeepsNoPieceOfAValue(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control=%v", control), func(t *testing.T) {
			s := newServer(t.TempDir(), "/usr/local/bin/devpod-link")
			pipe, fleetd := net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, fleetd) }()
			p := &pieces{next: make(chan []byte), waiting: make(chan struct{})}
			done := make(chan struct{})
			go func() { s.attach(pipe, p); close(done) }()
			give := func(b string) { <-p.waiting; p.next <- []byte(b) }
			// Lines without a value, as a pipe has them over hours, until
			// more than half of the buffer was read.
			filler := `{"id":999999}` + "\n"
			read := 0
			for ; read+len(filler) <= access.MostLine/2; read += len(filler) {
				give(filler)
			}
			// The last of them in one read with the first half of the line.
			line := `{"id":7,"values":{"token":"` + planted + `"}}` + "\n"
			cut := strings.Index(line, planted) + len(planted)/2
			give(strings.Repeat(filler, 2) + line[:cut])
			<-p.waiting // attach has moved the half line and wants the rest
			if control {
				there := found(string(p.buf)) || strings.Contains(string(p.buf), planted[:len(planted)/2])
				close(p.next)
				<-done
				if !there {
					t.Fatal("CONTROL FAILED: the half line is not in the buffer; the probe looks in the wrong place")
				}
				return
			}
			p.next <- []byte(line[cut:])
			<-p.waiting // the line was taken and wiped
			stale := strings.Contains(string(p.buf), planted[8:len(planted)/2])
			close(p.next)
			<-done
			if stale {
				t.Fatal("a piece of the value is still in serve's buffer after its line was wiped")
			}
		})
	}
}

// A line that is too long ends the pipe, and nothing of it stays in the
// buffer. The control looks before the pipe ends.
func TestAttackAttachKeepsNothingOfALineTooLong(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control=%v", control), func(t *testing.T) {
			s := newServer(t.TempDir(), "/usr/local/bin/devpod-link")
			pipe, fleetd := net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, fleetd) }()
			p := &pieces{next: make(chan []byte), waiting: make(chan struct{})}
			done := make(chan struct{})
			go func() { s.attach(pipe, p); close(done) }()
			long := `{"id":7,"values":{"token":"` + planted + strings.Repeat("x", access.MostLine)
			<-p.waiting
			p.next <- []byte(long[:access.MostLine/2])
			<-p.waiting
			if control {
				there := found(string(p.buf))
				close(p.next)
				<-done
				if !there {
					t.Fatal("CONTROL FAILED: the start of the line is not in the buffer")
				}
				return
			}
			p.next <- []byte(long[access.MostLine/2:])
			<-done
			if found(string(p.buf)) {
				t.Fatal("a piece of the value is still in serve's buffer after a line that is too long")
			}
		})
	}
}
