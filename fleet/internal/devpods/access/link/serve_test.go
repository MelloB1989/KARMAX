package link

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
)

// world is a broker with one devpod for each person; pods has it by chat.
type world struct {
	*access.Broker
	t      *testing.T
	pods   map[string]*server
	unlink map[string]context.CancelFunc
	asked  chan asked
	links  sync.WaitGroup
}

type asked struct {
	chat string
	devpods.Ask
}

func newWorld(t *testing.T, owners map[string]string) *world {
	w := &world{Broker: access.New(time.Now, nil), t: t, pods: map[string]*server{}, unlink: map[string]context.CancelFunc{}, asked: make(chan asked, 1000)}
	w.Owner = func(chat string) string { return owners[chat] }
	w.Notify = func(chat, _ string, data any) {
		if a, ok := data.(devpods.Ask); ok {
			w.asked <- asked{chat, a}
		}
	}
	of := map[string]*server{}
	for chat, owner := range owners {
		if of[owner] == nil {
			of[owner] = newServer(t.TempDir(), "/usr/local/bin/devpod-link")
		}
		w.pods[chat] = of[owner]
	}
	for _, chat := range oneOfEach(owners) {
		w.link(chat)
	}
	return w
}

// oneOfEach is one chat of each owner.
func oneOfEach(owners map[string]string) (chats []string) {
	seen := map[string]bool{}
	for _, chat := range slices.Sorted(maps.Keys(owners)) {
		if !seen[owners[chat]] {
			seen[owners[chat]] = true
			chats = append(chats, chat)
		}
	}
	return chats
}

// link joins the devpod that a chat is in to fleetd.
func (w *world) link(chat string) {
	fleet, pod := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	w.unlink[chat] = cancel
	s := w.pods[chat]
	w.links.Go(func() { _ = w.Link(ctx, w.Owner(chat), fleet, fleet) })
	w.links.Go(func() { defer pod.Close(); s.attach(pod, pod) })
}

// end stops all that runs, as a bubble needs.
func (w *world) end() {
	for _, stop := range w.unlink {
		stop()
	}
	w.links.Wait()
	for _, s := range w.pods {
		s.mu.Lock()
		s.wipe()
		if s.absent != nil {
			s.absent.Stop()
		}
		s.alone.Stop()
		s.mu.Unlock()
	}
}

// get is one command in a devpod.
func (w *world) get(chat, kind, name string) chan access.Reply {
	out := make(chan access.Reply, 1)
	go func() {
		pod, cmd := net.Pipe()
		defer cmd.Close()
		defer pod.Close()
		var r access.Reply
		if err := json.Unmarshal(w.pods[chat].get(pod, chat, kind, name), &r); err != nil {
			w.t.Error(err)
		}
		out <- r
	}()
	return out
}

func answer(token string) devpods.Answer {
	return devpods.Answer{Values: map[string]string{"token": token}}
}

func (w *world) hand(chat, login, value string) {
	w.t.Helper()
	got := w.get(chat, "github", "")
	a := <-w.asked
	if err := w.Answer(chat, login, a.ID, answer(value)); err != nil {
		w.t.Fatal(err)
	}
	if r := <-got; string([]byte(r.Values["token"])) != value {
		w.t.Fatalf("got %q", r.Refuse)
	}
}

func (w *world) holds(chat string) int {
	s := w.pods[chat]
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}

var github = []devpods.Offered{{Kind: "github"}}

// ann has a world with one chat, a client and an offer, in a bubble.
func ann(t *testing.T, do func(w *world, leave func())) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, map[string]string{"a": "ann"})
		defer w.end()
		leave := w.Connect("a", "Ann", "pc1") // however the login is written
		defer leave()
		if err := w.Offer("a", "ann", github); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		do(w, leave)
	})
}

func TestHeldUntilItExpiresAnHourAtMost(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		w.hand("a", "ann", token)
		kept := w.pods["a"].held[key{"", "github", ""}].Values["token"]
		time.Sleep(time.Hour - time.Second)
		if r := <-w.get("a", "github", ""); r.Values == nil || len(w.asked) != 0 {
			w.t.Fatal("it was asked again within the hour", r.Refuse)
		}
		time.Sleep(2 * time.Second)
		if w.holds("a") != 0 || strings.Trim(string([]byte(kept)), "\x00") != "" {
			w.t.Fatal("it is still there after an hour")
		}
		w.hand("a", "ann", token) // asked again
	})
}

func TestTheProgramItselfKeepsNothingLonger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t.TempDir(), "x")
		defer s.absent.Stop()
		defer s.alone.Stop()
		s.mu.Lock()
		s.client = true
		f := &flight{done: make(chan struct{})}
		s.keep(key{"a", "github", ""}, f, access.Reply{Values: access.Values{"token": access.Secret(token)}, Until: time.Now().Add(24 * time.Hour)})
		s.mu.Unlock()
		if !f.reply.Until.Equal(time.Now().Add(time.Hour)) {
			t.Fatal(f.reply.Until)
		}
		time.Sleep(time.Hour + time.Second)
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.held) != 0 {
			t.Fatal("still held")
		}
	})
}

func TestWipedTenMinutesAfterTheLastClientLeft(t *testing.T) {
	ann(t, func(w *world, leave func()) {
		w.hand("a", "ann", token)
		leave()
		time.Sleep(10*time.Minute - time.Second)
		if w.holds("a") != 1 {
			w.t.Fatal("wiped too early")
		}
		// A client that is back stops the time, and it starts anew.
		back := w.Connect("a", "ann", "pc1")
		time.Sleep(20 * time.Minute)
		if w.holds("a") != 1 {
			w.t.Fatal("wiped although a client is there")
		}
		back()
		time.Sleep(10*time.Minute + time.Second)
		if w.holds("a") != 0 {
			w.t.Fatal("not wiped")
		}
	})
}

func TestWipedTenMinutesAfterThePipeBroke(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		w.hand("a", "ann", token)
		w.unlink["a"]()
		synctest.Wait()
		if r := <-w.get("a", "github", ""); r.Values == nil {
			w.t.Fatal("what is held is not given", r.Refuse)
		}
		if r := <-w.get("a", "aws", "dev"); r.Refuse != noFleet {
			w.t.Fatal(r.Refuse)
		}
		time.Sleep(10*time.Minute + time.Second)
		if w.holds("a") != 0 {
			w.t.Fatal("not wiped")
		}
		w.link("a")
		synctest.Wait()
		w.hand("a", "ann", token)
	})
}

func TestANewPipeWithoutAClientDoesNotStopTheTime(t *testing.T) {
	ann(t, func(w *world, leave func()) {
		w.hand("a", "ann", token)
		leave()
		w.unlink["a"]()
		time.Sleep(6 * time.Minute)
		w.link("a")
		time.Sleep(4*time.Minute + time.Second)
		if w.holds("a") != 0 {
			w.t.Fatal("not wiped")
		}
	})
}

func TestWipedOnOrder(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		w.hand("a", "ann", token)
		w.Wipe("a")
		synctest.Wait()
		if w.holds("a") != 0 {
			w.t.Fatal("not wiped")
		}
		if out, _, _ := w.pods["a"].masks.apply("it was "+token, true); out != "it was [masked]" {
			w.t.Fatal("a wiped value is not masked any more")
		}
	})
}

func TestAWipeWithoutAPipeIsNotLost(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		w.hand("a", "ann", token)
		w.unlink["a"]()
		synctest.Wait()
		if how := w.Wipe("a"); how != devpods.Ordered || w.Access("a").Record[0].How != devpods.Ordered {
			w.t.Fatal("it says that it is done:", how)
		}
		w.link("a")
		synctest.Wait()
		if w.holds("a") != 0 {
			w.t.Fatal("still held")
		}
		if r := w.Access("a").Record; r[0].How != devpods.Wiped || r[1].How != devpods.Ordered {
			w.t.Fatalf("%+v", r[:2])
		}
		w.hand("a", "ann", token)
		_ = w.Offer("a", "ann", github)
		synctest.Wait()
		if w.holds("a") != 1 {
			w.t.Fatal("the same wipe came twice")
		}
		if how := w.Wipe("a"); how != devpods.Wiped || w.holds("a") != 0 {
			w.t.Fatal("not wiped at once:", how)
		}
	})
}

// slow is a pipe on which a line takes its time.
type slow struct {
	io.WriteCloser
	by atomic.Int64
}

func (s *slow) Write(p []byte) (int, error) {
	time.Sleep(time.Duration(s.by.Load()))
	return s.WriteCloser.Write(p)
}

// failing is a pipe on which nothing arrives after the first line.
type failing struct {
	io.WriteCloser
	lines int
}

func (f *failing) Write(p []byte) (int, error) {
	if f.lines++; f.lines > 1 {
		return 0, io.ErrClosedPipe
	}
	return f.WriteCloser.Write(p)
}

func TestAWipeThatCouldNotBeWrittenIsNotLost(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		w.hand("a", "ann", token)
		w.unlink["a"]()
		synctest.Wait()
		fleet, pod := net.Pipe()
		w.links.Go(func() { _ = w.Link(context.Background(), "ann", &failing{WriteCloser: fleet}, fleet) })
		w.links.Go(func() { defer pod.Close(); w.pods["a"].attach(pod, pod) })
		synctest.Wait()
		if how := w.Wipe("a"); how != devpods.Ordered || w.holds("a") != 1 {
			w.t.Fatal(how)
		}
		w.link("a")
		synctest.Wait()
		if w.holds("a") != 0 {
			w.t.Fatal("still held")
		}
	})
}

func TestAfterARestartOfFleetdAllIsWiped(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		w.hand("a", "ann", token)
		w.unlink["a"]()
		synctest.Wait()
		again := access.New(time.Now, nil)
		again.Owner = w.Owner
		w.Broker = again
		w.link("a")
		synctest.Wait()
		if w.holds("a") != 0 || len(w.Access("a").Record) != 0 {
			w.t.Fatal("still held, or on record as somebody's order")
		}
	})
}

func TestTheTimeCountsFromWhenTheClientLeft(t *testing.T) {
	ann(t, func(w *world, leave func()) {
		w.hand("a", "ann", token)
		w.unlink["a"]()
		synctest.Wait()
		fleet, pod := net.Pipe()
		late := &slow{WriteCloser: fleet}
		w.links.Go(func() { _ = w.Link(context.Background(), "ann", late, fleet) })
		w.links.Go(func() { defer pod.Close(); w.pods["a"].attach(pod, pod) })
		synctest.Wait()
		late.by.Store(int64(30 * time.Minute)) // the line waits in the pipe
		leave()
		time.Sleep(30*time.Minute - time.Second)
		if w.holds("a") != 1 {
			w.t.Fatal("the test is wrong: the line has arrived")
		}
		time.Sleep(2 * time.Second)
		fleet.Close()
		synctest.Wait()
		if w.holds("a") != 0 {
			w.t.Fatal("still held after 30 minutes without a client")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t.TempDir(), "x")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.client = true
		s.left(time.Now().Add(time.Hour)) // fleetd's clock is ahead
		if !s.gone.Equal(time.Now()) {
			t.Fatal(s.gone)
		}
		s.absent.Stop()
		s.alone.Stop()
	})
}

func TestFleetdsClockMayDiffer(t *testing.T) {
	for _, off := range []time.Duration{-time.Hour, -100 * time.Second, 100 * time.Second, time.Hour} {
		synctest.Test(t, func(t *testing.T) {
			w := newWorld(t, map[string]string{"a": "ann"})
			defer w.end()
			w.unlink["a"]()
			synctest.Wait()
			clock := func() time.Time { return time.Now().Add(off) }
			again := access.New(clock, nil)
			again.Owner, again.Notify = w.Owner, w.Notify
			w.Broker = again
			w.link("a")
			leave := w.Connect("a", "ann", "pc1")
			_ = w.Offer("a", "ann", github)
			synctest.Wait()

			until := clock().Add(time.Minute)
			got := w.get("a", "github", "")
			if err := w.Answer("a", "ann", (<-w.asked).ID, devpods.Answer{Values: answer(token).Values, Expires: &until}); err != nil {
				t.Fatal(err)
			}
			if r := <-got; !r.Until.Equal(time.Now().Add(time.Minute)) {
				t.Fatalf("%v off: until %v, %s", off, time.Until(r.Until), r.Refuse)
			}
			time.Sleep(time.Minute + time.Second)
			if w.holds("a") != 0 {
				t.Fatal("held after it expired")
			}
			w.hand("a", "ann", token)
			leave()
			time.Sleep(10*time.Minute - time.Second)
			if w.holds("a") != 1 {
				t.Fatalf("%v off: wiped too early", off)
			}
			time.Sleep(2 * time.Second)
			if w.holds("a") != 0 {
				t.Fatalf("%v off: not wiped", off)
			}
		})
	}
}

func TestADesertedDevpodEnds(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		s := w.pods["a"]
		over := func() bool {
			synctest.Wait()
			select {
			case <-s.deserted:
				return true
			default:
				return false
			}
		}
		time.Sleep(10 * time.Hour)
		if over() {
			w.t.Fatal("it ended although fleetd is there")
		}
		w.unlink["a"]()
		time.Sleep(mostAlone - time.Second)
		w.link("a") // a restart of fleetd
		time.Sleep(time.Hour)
		if over() {
			w.t.Fatal("it ended although fleetd came back")
		}
		w.unlink["a"]()
		time.Sleep(mostAlone + time.Second)
		if !over() {
			w.t.Fatal("it lives on")
		}
	})
}

func TestANameThatNoneHasIsNotSent(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		open := w.get("a", "github", "")
		id := (<-w.asked).ID
		for _, name := range []string{strings.Repeat("<", 1500), "a b", strings.Repeat("x", 129)} {
			if r := <-w.get("a", "aws", name); r.Refuse != "there is no such access" {
				w.t.Fatal(r.Refuse)
			}
		}
		if r := <-w.get("a", strings.Repeat("<", 1500), ""); r.Refuse != "there is no such access" {
			w.t.Fatal(r.Refuse)
		}
		if err := w.Answer("a", "ann", id, answer(token)); err != nil {
			w.t.Fatal("the link was cut:", err)
		}
		if r := <-open; r.Values == nil {
			w.t.Fatal(r.Refuse)
		}
	})
}

func TestAskedOnce(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		var all []chan access.Reply
		for range 30 {
			all = append(all, w.get("a", "github", ""))
		}
		synctest.Wait()
		if len(w.asked) != 1 {
			w.t.Fatalf("asked %d times", len(w.asked))
		}
		if err := w.Answer("a", "ann", (<-w.asked).ID, answer(token)); err != nil {
			w.t.Fatal(err)
		}
		for _, one := range all {
			if r := <-one; string([]byte(r.Values["token"])) != token {
				w.t.Fatal(r.Refuse)
			}
		}
	})
}

func TestACommandThatEndedAsksNoMore(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		pod, cmd := net.Pipe()
		go w.pods["a"].get(pod, "a", "github", "")
		id := (<-w.asked).ID
		cmd.Close()
		synctest.Wait()
		if err := w.Answer("a", "ann", id, answer(token)); err != access.ErrOver {
			w.t.Fatal(err)
		}
		pod.Close()
	})
}

func TestTheConfigFollowsTheOffer(t *testing.T) {
	ann(t, func(w *world, _ func()) {
		path := filepath.Join(w.pods["a"].dir, awsConfig)
		if err := w.Offer("a", "ann", []devpods.Offered{{Kind: "github"}, {Kind: "aws", Name: "dev", Set: map[string]string{"region": "eu-west-1"}}, {Kind: "aws", Name: "default"}}); err != nil {
			w.t.Fatal(err)
		}
		synctest.Wait()
		got, _ := os.ReadFile(path)
		_, got2, _ := strings.Cut(string(got), "\n\n")
		if want := "[profile dev]\ncredential_process = /usr/local/bin/devpod-link aws dev\nregion = eu-west-1\n\n[default]\ncredential_process = /usr/local/bin/devpod-link aws default\n"; got2 != want {
			w.t.Fatalf("%s", got)
		}
		_ = w.Offer("a", "ann", nil)
		synctest.Wait()
		if got, _ := os.ReadFile(path); strings.Contains(string(got), "[") {
			w.t.Fatalf("%s", got)
		}
	})
}

func TestABrokenProgramEndsTheLink(t *testing.T) {
	for _, sent := range []string{"nonsense\n", `{"id":0}` + "\n", strings.Repeat("x", 5000)} {
		b := access.New(time.Now, nil)
		fleet, pod := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, pod) }()
		go func() { _, _ = io.WriteString(pod, sent) }()
		if err := b.Link(t.Context(), "ann", fleet, fleet); err == nil {
			t.Errorf("%.20q was taken", sent)
		}
	}
}

// Two chats of one person and one of another's, all at once: a value says for
// whom it was made, and must never be seen anywhere else.
func TestNeverAnothersValue(t *testing.T) {
	owners := map[string]string{"a1": "ann", "a2": "ann", "b1": "bob"}
	chats := []string{"a1", "a2", "b1"}
	w := newWorld(t, owners)
	defer w.end()
	profiles := []devpods.Offered{{Kind: "github"}}
	for i := range 5 {
		profiles = append(profiles, devpods.Offered{Kind: "aws", Name: fmt.Sprint("p", i), Ask: i < 2}) // p0 and p1 are for one chat alone
	}
	for chat, login := range owners {
		defer w.Connect(chat, login, "pc")()
		if err := w.Offer(chat, login, profiles); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range w.pods {
		for there := false; !there; time.Sleep(time.Millisecond) {
			s.mu.Lock()
			there = s.pipe != nil && s.client && len(s.single) == 2
			s.mu.Unlock()
		}
	}
	mark := func(chat, kind, name string) string {
		return fmt.Sprintf("%016x-for-%s-%s-%s-", rand.Uint64(), chat, kind, name)
	}
	stop := make(chan struct{})
	var clients sync.WaitGroup
	defer clients.Wait()
	defer close(stop)
	for range 4 {
		clients.Go(func() {
			for {
				var a asked
				select {
				case a = <-w.asked:
				case <-stop:
					return
				}
				in := time.Now().Add(time.Minute)
				ans := devpods.Answer{Expires: &in, Values: map[string]string{}}
				for _, k := range access.Kinds[a.Kind].Values {
					ans.Values[k] = mark(a.chat, a.Kind, a.Name)
				}
				// First the wrong ones try: another person here, and the right one elsewhere.
				for _, chat := range chats {
					for _, login := range []string{"ann", "bob"} {
						if chat == a.chat && login == owners[chat] {
							continue
						}
						if w.Answer(chat, login, a.ID, answer("for-nobody-0123456789")) == nil {
							t.Error("a stranger's answer was taken")
						}
					}
				}
				if err := w.Answer(a.chat, owners[a.chat], a.ID, ans); err != nil && err != access.ErrOver {
					t.Error(err)
				}
			}
		})
	}
	const rounds, atOnce = 10_000, 16
	var got atomic.Int64
	var commands sync.WaitGroup
	for range atOnce {
		commands.Go(func() {
			for range rounds / atOnce {
				chat, o := chats[rand.IntN(3)], profiles[rand.IntN(len(profiles))]
				switch rand.IntN(12) {
				case 0:
					w.Wipe(chat)
				case 1, 2, 3:
					s := w.pods[chat]
					s.mu.Lock()
					s.forget(key{"", o.Kind, o.Name})
					s.forget(key{chat, o.Kind, o.Name})
					s.mu.Unlock()
				}
				r := <-w.get(chat, o.Kind, o.Name)
				for _, v := range r.Values {
					whose := string([]byte(v))
					is := func(chat string) bool {
						return strings.HasSuffix(whose, fmt.Sprintf("-for-%s-%s-%s-", chat, o.Kind, o.Name))
					}
					if !is(chat) && (o.Ask || owners[chat] != "ann" || !is("a1") && !is("a2")) {
						t.Errorf("%s got %s of %s %s", chat, whose, o.Kind, o.Name)
					}
				}
				if r.Values != nil {
					got.Add(1)
				} else if r.Refuse != "the person took the access back" { // a wipe came between
					t.Errorf("refused: %s", r.Refuse)
				}
			}
		})
	}
	commands.Wait()
	if got.Load() < rounds/2 {
		t.Fatalf("only %d of %d rounds got a value", got.Load(), rounds)
	}
}

// annAndBob has a devpod of ann's with the chats a1 and a2, and one of bob's
// with b1. Production is offered to all, to be asked for.
func annAndBob(t *testing.T, do func(w *world)) {
	synctest.Test(t, func(t *testing.T) {
		owners := map[string]string{"a1": "ann", "a2": "ann", "b1": "bob"}
		w := newWorld(t, owners)
		defer w.end()
		for chat, login := range owners {
			defer w.Connect(chat, login, "pc")()
			if err := w.Offer(chat, login, []devpods.Offered{{Kind: "github"}, {Kind: "aws", Name: "prod", Ask: true}}); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		do(w)
	})
}

func prod(value string) devpods.Answer {
	in := time.Now().Add(time.Hour)
	return devpods.Answer{Expires: &in, Values: map[string]string{"access_key_id": value, "secret_access_key": value, "session_token": value}}
}

func (w *world) newest(chat string) devpods.Record {
	synctest.Wait()
	if all := w.Access(chat).Record; len(all) > 0 {
		return all[0]
	}
	return devpods.Record{}
}

func TestAFurtherChatUsesWhatIsThere(t *testing.T) {
	annAndBob(t, func(w *world) {
		w.hand("a1", "ann", token)
		for range 3 {
			if r := <-w.get("a2", "github", ""); string([]byte(r.Values["token"])) != token || len(w.asked) != 0 {
				w.t.Fatal("asked again for a second chat", r.Refuse)
			}
		}
		if r := w.newest("a2"); r.How != devpods.Shared || r.Kind != "github" || len(w.Access("a2").Record) != 2 { // it, and a1's answer
			w.t.Fatalf("%+v", w.Access("a2").Record)
		}
		if len(w.Access("a1").Record) != 1 {
			w.t.Fatalf("%+v", w.Access("a1").Record)
		}
		// Bob is asked for his own.
		w.hand("b1", "bob", secret)
	})
}

// A further chat can say what is there for it, before it uses any of it.
func TestTheRecordTellsAFurtherChatWhatIsThere(t *testing.T) {
	annAndBob(t, func(w *world) {
		w.hand("a1", "ann", token)
		got := w.get("a1", "aws", "prod")
		if err := w.Answer("a1", "ann", (<-w.asked).ID, prod("made-up-key-for-a1")); err != nil {
			w.t.Fatal(err)
		}
		<-got
		synctest.Wait()
		for chat, want := range map[string]int{"a1": 2, "a2": 1, "b1": 0} {
			if r := w.Access(chat).Record; len(r) != want || want == 1 && (r[0].Kind != "github" || r[0].How != devpods.Answered || r[0].Until == nil) {
				w.t.Fatalf("%s: %+v", chat, r)
			}
		}
		w.Wipe("a1")
		if r := w.Access("a2").Record; len(r) != 2 || r[0].How != devpods.Wiped {
			w.t.Fatalf("%+v", r)
		}
		w.hand("a1", "ann", token)
		time.Sleep(time.Hour)
		if r := w.Access("a2").Record; len(r) != 2 {
			w.t.Fatalf("it has expired: %+v", r)
		}
	})
}

func TestProductionIsForTheChatThatAsked(t *testing.T) {
	annAndBob(t, func(w *world) {
		first, second := w.get("a1", "aws", "prod"), w.get("a2", "aws", "prod")
		for range 2 {
			a := <-w.asked
			if err := w.Answer(a.chat, "ann", a.ID, prod("made-up-key-for-"+a.chat)); err != nil {
				w.t.Fatal(err)
			}
		}
		one, two := <-first, <-second
		if string([]byte(one.Values["session_token"])) != "made-up-key-for-a1" || string([]byte(two.Values["session_token"])) != "made-up-key-for-a2" {
			w.t.Fatal("a chat has not its own", one.Refuse, two.Refuse)
		}
		// When a chat has ended, only what it had is gone.
		w.End("a2")
		synctest.Wait()
		if w.holds("a1") != 1 || w.pods["a1"].held[key{"a1", "aws", "prod"}] == nil {
			w.t.Fatal("the wrong one is gone, or none")
		}
		if r := <-w.get("a1", "aws", "prod"); r.Values == nil || len(w.asked) != 0 {
			w.t.Fatal(r.Refuse)
		}
	})
}

func TestWhatBecomesProductionIsNotSharedAnyMore(t *testing.T) {
	annAndBob(t, func(w *world) {
		w.hand("a1", "ann", token)
		if err := w.Offer("a1", "ann", []devpods.Offered{{Kind: "github", Ask: true}}); err != nil {
			w.t.Fatal(err)
		}
		synctest.Wait()
		got := w.get("a2", "github", "")
		a := <-w.asked
		if err := w.Answer("a2", "ann", a.ID, devpods.Answer{Refuse: "not here"}); err != nil {
			w.t.Fatal(err)
		}
		if r := <-got; r.Values != nil {
			w.t.Fatal("it was shared")
		}
	})
}

func TestTwoChatsAtOnceAreOneQuestion(t *testing.T) {
	annAndBob(t, func(w *world) {
		first := w.get("a1", "github", "")
		synctest.Wait()
		second := w.get("a2", "github", "")
		synctest.Wait()
		if len(w.asked) != 1 {
			w.t.Fatal(len(w.asked))
		}
		if err := w.Answer("a1", "ann", (<-w.asked).ID, answer(token)); err != nil {
			w.t.Fatal(err)
		}
		if one, two := <-first, <-second; one.Values == nil || two.Values == nil {
			w.t.Fatal(one.Refuse, two.Refuse)
		}
		if r := w.newest("a2"); r.How != devpods.Shared {
			w.t.Fatalf("%+v", r)
		}
		// A refusal is one chat's: the other asks for itself.
		w.Wipe("a1")
		synctest.Wait()
		first = w.get("a1", "github", "")
		synctest.Wait()
		second = w.get("a2", "github", "")
		synctest.Wait()
		_ = w.Answer("a1", "ann", (<-w.asked).ID, devpods.Answer{Refuse: "not here"})
		a := <-w.asked
		if a.chat != "a2" {
			w.t.Fatal(a.chat)
		}
		_ = w.Answer("a2", "ann", a.ID, answer(token))
		if one, two := <-first, <-second; one.Values != nil || two.Values == nil {
			w.t.Fatal("a refusal went to the wrong chat", two.Refuse)
		}
	})
}

func TestAWipeIsForAllChatsOfThePerson(t *testing.T) {
	annAndBob(t, func(w *world) {
		w.hand("a1", "ann", token)
		w.hand("b1", "bob", secret)
		if how := w.Wipe("a2"); how != devpods.Wiped || w.holds("a1") != 0 || w.holds("b1") != 1 {
			w.t.Fatal(how, w.holds("a1"), w.holds("b1"))
		}
		for _, chat := range []string{"a1", "a2"} {
			if r := w.newest(chat); r.How != devpods.Wiped {
				w.t.Fatalf("%s: %+v", chat, r)
			}
		}
		if r := w.newest("b1"); r.How != devpods.Answered {
			w.t.Fatalf("%+v", r)
		}
	})
}

func TestTheTimeCountsFromTheLastClientOfAnyChat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t, map[string]string{"a1": "ann", "a2": "ann"})
		defer w.end()
		first, second := w.Connect("a1", "ann", "pc"), w.Connect("a2", "ann", "pc")
		_ = w.Offer("a1", "ann", github)
		synctest.Wait()
		w.hand("a1", "ann", token)
		first()
		time.Sleep(30 * time.Minute)
		if w.holds("a1") != 1 {
			t.Fatal("wiped although a client is there on another chat")
		}
		second()
		time.Sleep(10*time.Minute + time.Second)
		if w.holds("a1") != 0 {
			t.Fatal("not wiped")
		}
	})
}

// A devpod that names a chat of somebody else gets nothing, and nobody is asked.
func TestADevpodAsksForItsOwnersChatsAlone(t *testing.T) {
	annAndBob(t, func(w *world) {
		w.hand("b1", "bob", secret)
		for _, chat := range []string{"b1", "nobodys"} {
			pod, cmd := net.Pipe()
			var r access.Reply
			_ = json.Unmarshal(w.pods["a1"].get(pod, chat, "github", ""), &r)
			if r.Values != nil || !strings.Contains(r.Refuse, "no chat of the person") || len(w.asked) != 0 {
				w.t.Fatal(chat, r.Refuse)
			}
			cmd.Close()
			pod.Close()
		}
	})
}

// The commands themselves, over the real sockets.

func TestMain(m *testing.M) {
	if os.Getenv("DEVPOD_LINK_AS") != "" {
		os.Exit(Run(os.Args, os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func program(t *testing.T) *world {
	dir, err := os.MkdirTemp("", "dl") // a socket's path has 100 characters at most
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEVPOD_DIR", dir)
	s := newServer(dir, "/usr/local/bin/devpod-link")
	here := func(chat string) {
		if err := errors.Join(os.MkdirAll(filepath.Join(dir, chatsDir), 0o700), os.WriteFile(filepath.Join(dir, chatsDir, fmt.Sprint(os.Getuid())), []byte(chat), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	here("a")
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan error, 1)
	go func() { over <- s.serve(ctx) }()
	w := &world{Broker: access.New(time.Now, nil), t: t, asked: make(chan asked, 10), pods: map[string]*server{"a": s}}
	w.Owner = func(string) string { return "ann" }
	w.Notify = func(_, _ string, data any) {
		if a, ok := data.(devpods.Ask); ok {
			w.asked <- asked{"a", a}
		}
	}
	for range 500 {
		if at, err := os.Stat(filepath.Join(dir, controlSocket)); err == nil && at.Mode().Perm() == 0o600 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// As P1 does it, but without docker exec.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	link, unlink := context.WithCancel(context.Background())
	attached := make(chan struct{})
	go func() {
		defer close(attached)
		Run([]string{"devpod-link", "attach"}, inR, outW, io.Discard)
		outW.Close()
	}()
	go func() { _ = w.Link(link, "ann", inW, outR) }()
	leave := w.Connect("a", "ann", "pc1")
	if err := w.Offer("a", "ann", append([]devpods.Offered{{Kind: "aws", Name: "dev"}}, github...)); err != nil {
		t.Fatal(err)
	}
	for range 500 {
		s.mu.Lock()
		there := s.client
		s.mu.Unlock()
		if there {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() {
		leave()
		unlink()
		<-attached
		cancel()
		if err := <-over; err != nil {
			t.Error(err)
		}
		os.RemoveAll(dir)
	})
	return w
}

func run(in string, args ...string) (int, string, string) {
	var out, errs strings.Builder
	code := Run(args, strings.NewReader(in), &out, &errs)
	return code, out.String(), errs.String()
}

func (w *world) reply(a devpods.Answer) {
	go func() {
		if err := w.Answer("a", "ann", (<-w.asked).ID, a); err != nil {
			w.t.Error(err)
		}
	}()
}

func TestGit(t *testing.T) {
	w := program(t)
	const q = "protocol=https\nhost=github.com\n\n"
	w.reply(answer(token))
	for range 2 {
		if code, out, errs := run(q, "/usr/bin/git-credential-devpod", "get"); code != 0 || out != "username=x-access-token\npassword="+token+"\n" {
			t.Fatal(code, out, errs)
		}
	}
	for _, other := range []string{"protocol=https\nhost=example.com\n\n", "protocol=http\nhost=github.com\n\n", ""} {
		if code, out, _ := run(other, "devpod-link", "git", "get"); code != 0 || out != "" {
			t.Fatal(code, out)
		}
	}
	run(q, "devpod-link", "git", "store")
	run(q, "devpod-link", "git", "erase")
	w.reply(devpods.Answer{Refuse: "not today"})
	if code, out, errs := run(q, "devpod-link", "git", "get"); code != 1 || out != "quit=1\n" || !strings.Contains(errs, "not today") {
		t.Fatal(code, out, errs)
	}
}

func TestAWSAndGet(t *testing.T) {
	w := program(t)
	until := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	w.reply(devpods.Answer{Expires: &until, Values: map[string]string{"access_key_id": "ASIAMADEUPFORTESTS00", "secret_access_key": secret, "session_token": token}})
	code, out, errs := run("", "devpod-link", "aws", "dev")
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 {
		t.Fatal(code, out, errs)
	}
	if got["Version"] != 1.0 || got["SecretAccessKey"] != secret || got["Expiration"] != until.UTC().Format(time.RFC3339) {
		t.Fatal(got)
	}
	if code, out, _ := run("", "devpod-link", "get", "aws", "dev"); code != 0 || !strings.Contains(out, secret) {
		t.Fatal(code, out)
	}
	if code, _, errs := run("", "devpod-link", "aws", "prod"); code != 1 || !strings.Contains(errs, "does not offer aws prod") {
		t.Fatal(code, errs)
	}
}

func TestLoginAndMask(t *testing.T) {
	program(t)
	const login = `{"login":{"accessToken":"made-up-login-0123456789-abcdef","refreshToken":"made-up-refresh-0123456789-abc","scopes":["user:sessions:all"],"expiresAt":1}}`
	if code, _, _ := run("", "devpod-link", "login", "get"); code != 1 {
		t.Fatal("there is a login")
	}
	if code, _, errs := run(`{"nothing":"here"}`, "devpod-link", "login", "set"); code != 1 || !strings.Contains(errs, "no token") {
		t.Fatal(code, errs)
	}
	if code, _, errs := run(login, "devpod-link", "login", "set"); code != 0 {
		t.Fatal(errs)
	}
	if code, out, _ := run("", "devpod-link", "login", "get"); code != 0 || out != login {
		t.Fatal(code, out)
	}
	long := strings.Repeat("an ordinary line\n", 20_000)
	if code, out, errs := run(long, "devpod-link", "mask"); code != 0 || out != long {
		t.Fatal(code, len(out), errs)
	}
	if code, out, _ := run(long+"made-up-refresh-0123456789-abc user:sessions:all", "devpod-link", "mask"); code != maskedSome || out != long+"[masked] user:sessions:all" {
		t.Fatal(code, len(out))
	}
	if code, out, _ := run(line(0, "text_delta", "text", "x made-up-login-01"), "devpod-link", "mask", "--stream-json"); code != maskedSome || !strings.Contains(out, `"x [masked]"`) && !strings.Contains(out, `"[masked]"`) {
		t.Fatal(code, out)
	}
}

type brokenReader struct{ io.Reader }

func (b brokenReader) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func TestMaskFailsClosed(t *testing.T) {
	t.Setenv("DEVPOD_DIR", t.TempDir())
	if code, out, _ := run("text", "devpod-link", "mask"); code != 1 || out != "" {
		t.Fatal("masked without a server", code, out)
	}
	program(t)
	if code := Run([]string{"devpod-link", "mask"}, brokenReader{strings.NewReader("text")}, io.Discard, io.Discard); code != 1 {
		t.Fatal("half a text passed", code)
	}
	// serve is gone in the middle of the text.
	dir, _ := os.MkdirTemp("", "dl")
	defer os.RemoveAll(dir)
	t.Setenv("DEVPOD_DIR", dir)
	in, err := net.Listen("unix", filepath.Join(dir, askSocket))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	go func() {
		conn, _ := in.Accept()
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_, _ = frames{conn}.Write([]byte("te"))
		conn.Close()
	}()
	if code, _, _ := run("text", "devpod-link", "mask"); code != 1 {
		t.Fatal("half a text passed", code)
	}
}

func TestControlIsForServesOwnUser(t *testing.T) {
	w := program(t)
	at, err := os.Stat(filepath.Join(w.pods["a"].dir, controlSocket))
	if err != nil || at.Mode().Perm() != 0o600 {
		t.Fatal(at.Mode(), err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if sameUser(a) {
		t.Fatal("a connection of nobody's passed")
	}
	// What only fleetd may say is not heard on the socket for all.
	c := command{dir: w.pods["a"].dir}
	conn, err := c.dial(askSocket, request{Op: "attach"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if said, _ := io.ReadAll(conn); len(said) != 0 {
		t.Fatal(string(said))
	}
}

// Who is no chat's user, or that of one that has ended, gets no access and no
// login; what it writes is masked all the same.
func TestAUserWithoutAChat(t *testing.T) {
	w := program(t)
	w.reply(answer(token))
	if code, _, errs := run("", "devpod-link", "get", "github"); code != 0 {
		t.Fatal(errs)
	}
	if code, _, errs := run("made-up-login-0123456789", "devpod-link", "login", "set"); code != 0 {
		t.Fatal(errs)
	}
	file := filepath.Join(w.pods["a"].dir, chatsDir, fmt.Sprint(os.Getuid()))
	for _, text := range []string{"", "\n", "../a", "a b"} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, out, errs := run("", "devpod-link", "get", "github"); code != 1 || out != "" || !strings.Contains(errs, "no chat") {
			t.Fatalf("%q: %d %s %s", text, code, out, errs)
		}
		if code, out, _ := run("", "devpod-link", "login", "get"); code != 1 || out != "" {
			t.Fatalf("%q: %d %s", text, code, out)
		}
		if code, out, _ := run(token, "devpod-link", "mask"); code != maskedSome || out != Masked {
			t.Fatal(code, out)
		}
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run("", "devpod-link", "get", "github"); code != 1 {
		t.Fatal(code)
	}
}

func TestGh(t *testing.T) {
	w := program(t)
	self, _ := os.Executable()
	ours, real := t.TempDir(), t.TempDir()
	if err := os.Symlink(self, filepath.Join(ours, "gh")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "gh"), []byte("#!/bin/sh\necho \"$GH_TOKEN $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gh := func(args ...string) string {
		cmd := exec.Command(filepath.Join(ours, "gh"), args...)
		cmd.Env = append(os.Environ(), "PATH="+ours+":"+real+":/bin:/usr/bin", "DEVPOD_LINK_AS=gh", "GH_TOKEN=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	if out := gh("--version"); out != " --version\n" {
		t.Fatal(out)
	}
	w.reply(answer(token))
	if out := gh("pr", "list"); out != token+" pr list\n" {
		t.Fatal(out)
	}
}
