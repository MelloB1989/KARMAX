package link

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// tap keeps the buffer that it is read into, and how long each line was.
type tap struct {
	io.Reader
	buf   []byte
	lines []string
}

func (p *tap) Read(b []byte) (int, error) {
	if p.buf == nil {
		p.buf = b
	}
	n, err := p.Reader.Read(b)
	p.lines = append(p.lines, string(b[:n]))
	return n, err
}

// What a value leaves in the relay's buffer between fleetd and serve, after a
// real Broker's answer and its wipe. The control is the relay as it was,
// io.Copy, whose buffer keeps what the next line does not cover. That next
// line, the state with the wipe, covers all of a short token's answer, and the
// start of any other: so a hunt for a short value, or for the first bytes of a
// long one, can miss the fault. The end of a long value shows it.
func TestAttackRelayAfterTheWipe(t *testing.T) {
	long := "madeUpLong" + strings.Repeat("0123456789", 200) + planted
	copies := func(w io.Writer, r io.Reader) error { _, err := io.Copy(w, r); return err }
	for _, k := range attackKinds {
		for _, control := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/control=%v", k.name, control), func(t *testing.T) {
				w := newWorld(t, nil)
				w.Owner = func(string) string { return "ann" }
				s := newServer(t.TempDir(), "/usr/local/bin/devpod-link")
				w.pods["a"] = s
				inR, inW := io.Pipe()
				pod, end := net.Pipe()
				ctx, cancel := context.WithCancel(context.Background())
				w.unlink["a"] = cancel
				w.links.Go(func() { _ = w.Link(ctx, "ann", inW, end) })
				w.links.Go(func() { defer pod.Close(); s.attach(pod, pod) })
				in := &tap{Reader: inR}
				over := make(chan struct{})
				go func() {
					defer close(over)
					if control {
						_ = copies(end, in)
					} else {
						_ = relay(end, in)
					}
				}()
				defer w.Connect("a", "ann", "pc1")()
				if err := w.Offer("a", "ann", []devpods.Offered{k.offer}); err != nil {
					t.Fatal(err)
				}
				until := func(what string, is func() bool) {
					t.Helper()
					for range 500 {
						s.mu.Lock()
						yes := is()
						s.mu.Unlock()
						if yes {
							return
						}
						time.Sleep(10 * time.Millisecond)
					}
					t.Fatal("did not come:", what)
				}
				until("the first state", func() bool { return s.client })
				got := w.get("a", k.offer.Kind, k.offer.Name)
				if err := w.Answer("a", "ann", (<-w.asked).ID, k.answer(long, time.Now().Add(time.Hour))); err != nil {
					t.Fatal(err)
				}
				if r := <-got; r.Refuse != "" {
					t.Fatal(r.Refuse)
				}
				w.Wipe("a")
				until("the wipe", func() bool { return s.wiped > 0 })
				w.end()
				<-over
				answer, state := 0, 0
				for _, l := range in.lines {
					if strings.Contains(l, planted) {
						answer, state = len(l), 0
					} else {
						state = max(state, len(l))
					}
				}
				t.Logf("the answer has %d bytes, the longest line after it %d", answer, state)
				if answer == 0 {
					t.Fatal("the answer did not go through the relay")
				}
				if there := strings.Contains(string(in.buf), planted); there != control {
					t.Fatalf("the value in the relay's buffer after the wipe: %v", there)
				}
			})
		}
	}
}

// The buffer is clear as soon as a line was written, not when the pipe ends,
// and also when it could not be written.
func TestAttackRelayClearsAfterEachWrite(t *testing.T) {
	line := `{"id":7,"values":{"token":"` + planted + `"}}` + "\n"
	p := &pieces{next: make(chan []byte), waiting: make(chan struct{})}
	var out strings.Builder
	done := make(chan error)
	go func() { done <- relay(&out, p) }()
	<-p.waiting
	p.next <- []byte(line)
	<-p.waiting // it was written, and more is wanted
	if out.String() != line {
		t.Error("the line did not go through:", out.String())
	}
	if strings.Contains(string(p.buf), planted) {
		t.Error("the value is still in the buffer after it was written")
	}
	close(p.next)
	if err := <-done; err != nil {
		t.Error(err)
	}

	in := &tap{Reader: strings.NewReader(line)}
	r, w := io.Pipe()
	r.Close()
	if err := relay(w, in); err == nil {
		t.Error("a write that failed is not said")
	}
	if len(in.lines) != 1 || strings.Contains(string(in.buf), planted) {
		t.Error("the value is still in the buffer after a write that failed")
	}
}

// What was read together with the request goes on to attach, and nothing of it
// stays where it was read. The control looks before attach takes it.
func TestAttackRequestKeepsNothingReadPastIt(t *testing.T) {
	line := `{"op":"attach"}` + "\n" + `{"id":7,"values":{"token":"` + planted + `"}}` + "\n"
	for _, how := range []string{"taken", "not taken"} {
		t.Run(how, func(t *testing.T) {
			p := &pieces{next: make(chan []byte), waiting: make(chan struct{})}
			go func() { <-p.waiting; p.next <- []byte(line) }()
			q, r, err := readRequest(p)
			if err != nil || q.Op != "attach" {
				t.Fatal(q, err)
			}
			if !strings.Contains(string(p.buf), planted) {
				t.Fatal("CONTROL FAILED: the value is not in the buffer before it is taken")
			}
			if how == "not taken" {
				r.wipe()
			} else {
				s := newServer(t.TempDir(), "/usr/local/bin/devpod-link")
				pipe, fleetd := net.Pipe()
				go func() { _, _ = io.Copy(io.Discard, fleetd) }()
				f := &flight{done: make(chan struct{})}
				s.mu.Lock()
				s.flights[key{"a", devpods.GitHub, ""}] = f
				f.id = 7
				s.mu.Unlock()
				done := make(chan struct{})
				go func() { s.attach(pipe, r); close(done) }()
				<-p.waiting // attach took the line and asks for more
				select {
				case <-f.done:
				default:
					t.Error("the line that was read past the request did not come to attach")
				}
				defer func() { close(p.next); <-done }()
			}
			if strings.Contains(string(p.buf), planted) {
				t.Fatal("the value is still in the buffer that the request was read into")
			}
		})
	}
}

// A request comes in any pieces; one that is too long, cut off or no JSON is none.
func TestReadRequest(t *testing.T) {
	const q = `{"op":"get","kind":"github"}` + "\n"
	got, r, err := readRequest(iotest.OneByteReader(strings.NewReader(q + "rest")))
	if err != nil || got.Op != "get" || got.Kind != "github" {
		t.Fatal(got, err)
	}
	if rest, err := io.ReadAll(r); err != nil || string(rest) != "rest" {
		t.Fatalf("%q %v", rest, err)
	}
	for _, bad := range []string{"", q[:len(q)-1], "x\n", strings.Repeat(" ", 4<<10) + q} {
		if _, _, err := readRequest(strings.NewReader(bad)); err == nil {
			t.Errorf("%.40q was taken", bad)
		}
	}
}

// git's request that breaks off is none, whatever it said before: no value
// comes out. The control is the same request, whole.
func TestAttackGitRequestReadInPart(t *testing.T) {
	w := program(t)
	w.reply(answer(planted))
	const q = "protocol=https\nhost=github.com\n"
	git := func(in io.Reader) (int, string) {
		var out strings.Builder
		code := Run([]string{"devpod-link", "git", "get"}, in, &out, io.Discard)
		return code, out.String()
	}
	if code, out := git(strings.NewReader(q + "\n")); code != 0 || !strings.Contains(out, planted) {
		t.Fatal("CONTROL FAILED: the whole request is not answered:", code)
	}
	for name, in := range map[string]io.Reader{
		"the pipe breaks":    io.MultiReader(strings.NewReader(q), iotest.ErrReader(errors.New("broken"))),
		"a line without end": strings.NewReader(q + strings.Repeat("x", 1<<20)),
	} {
		if code, out := git(in); code != 1 || out != "" {
			t.Errorf("%s: code %d, answered: %v", name, code, out != "")
		}
	}
}
