package devpods

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func token(v string) Kind {
	return func(context.Context, Offered) (Answer, error) {
		return Answer{Values: map[string]string{"token": v}}, nil
	}
}

func keys(until time.Time) Kind {
	return func(context.Context, Offered) (Answer, error) {
		return Answer{Expires: &until, Values: map[string]string{"access_key_id": "a", "secret_access_key": "b", "session_token": "c"}}, nil
	}
}

var github = []Offered{{Kind: GitHub}}

func TestCutInAnAnswer(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	p := s.person(Options{Access: github})
	s.say("delta", map[string]string{"id": "answer-1", "text": "one"}, false)
	s.say("delta", map[string]string{"id": "answer-1", "text": "two"}, true) // half of it, and the line breaks
	s.say("delta", map[string]string{"id": "answer-1", "text": "three"}, false)
	s.say("message", map[string]string{"id": "answer-1", "text": "one two three"}, false)
	s.wait("the message", func() bool { return len(p.got("message")) > 0 })
	if got := strings.Join(p.got("delta"), ""); strings.Count(got, "text") != 3 || !strings.Contains(got, "two") {
		t.Errorf("deltas: %s", got)
	}
	s.wait("the second offer", func() bool { return s.offers() == 2 })
	if on, off := p.got(EventOnline), p.got(EventOffline); len(on) != 2 || len(off) != 1 {
		t.Errorf("online %v, offline %v", on, off)
	}
	p.stop()
	if err := <-p.over; !errors.Is(err, context.Canceled) {
		t.Errorf("Stream = %v", err)
	}
}

func TestCutInARequest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		cut  func(s *standIn)
		half bool
	}{
		{"in the event", func(*standIn) {}, true},
		{"before the answer", func(s *standIn) { s.cut("before POST answer", 2) }, false},
		{"after the answer", func(s *standIn) { s.cut("after POST answer", 1) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t)
			var ran atomic.Int32
			p := s.person(Options{Access: github, Kinds: map[string]Kind{GitHub: func(ctx context.Context, o Offered) (Answer, error) {
				ran.Add(1)
				return token("made-up")(ctx, o)
			}}})
			c.cut(s)
			s.ask("ask-1", GitHub, "", c.half)
			if a := s.answered("ask-1"); a.Values["token"] != "made-up" {
				t.Errorf("answer %+v", a)
			}
			s.wait("its end", func() bool { return len(p.got(EventAccessOver)) == 1 })
			if n := ran.Load(); n != 1 {
				t.Errorf("the command ran %d times", n)
			}
			if got := p.got(EventProblem); len(got) != 0 {
				t.Errorf("problems: %s", got)
			}
		})
	}
}

// The line is lost while the person's command runs: its answer goes out over the next one.
func TestCutWhileTheCommandRuns(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	begun, goOn := make(chan struct{}, 9), make(chan struct{})
	s.person(Options{Access: github, Kinds: map[string]Kind{GitHub: func(ctx context.Context, o Offered) (Answer, error) {
		begun <- struct{}{}
		<-goOn
		return token("made-up")(ctx, o)
	}}})
	s.ask("ask-1", GitHub, "", false)
	<-begun
	s.cut("before GET /stream", 1)
	s.cutStreams()
	close(goOn)
	s.answered("ask-1")
	if len(begun) != 0 {
		t.Error("the command ran again")
	}
}

// A request that ends while there is no connection takes its question away.
func TestOverWhileOffline(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	asked, gone := make(chan struct{}), make(chan struct{})
	p := s.person(Options{Access: []Offered{{Kind: AWS, Name: "prod", Ask: true}}, Confirm: func(ctx context.Context, a Ask) bool {
		close(asked)
		<-ctx.Done()
		close(gone)
		return true
	}})
	s.ask("ask-1", AWS, "prod", false)
	<-asked
	s.mu.Lock()
	s.all(false, "")
	s.streams = map[int]*line{} // so that the end reaches nobody
	s.close("ask-1", Late)
	s.mu.Unlock()
	<-gone
	s.wait("the event", func() bool { return len(p.got(EventAccessOver)) == 1 })
	if n := s.count("POST answer"); n != 0 {
		t.Errorf("%d answers after it was over", n)
	}
}

// The answer to an offer overtakes the stream, and has a request no more whose
// end the stream still brings: the client is told of one end, and asks nobody twice.
func TestOfferOvertakesTheStream(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, how string
		cut       bool
	}{
		{"on one stream", Late, false},
		{"after a cut", Gone, true}, // how it ended is not known yet
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t)
			begun := make(chan struct{}, 9)
			p := s.person(Options{Access: github, Kinds: map[string]Kind{GitHub: func(ctx context.Context, _ Offered) (Answer, error) {
				begun <- struct{}{}
				<-ctx.Done()
				return Answer{}, ctx.Err()
			}}})
			s.ask("ask-1", GitHub, "", false)
			<-begun
			hold := make(chan struct{})
			s.mu.Lock()
			s.hold = hold
			s.atOffer = func() {
				if !s.ended["ask-1"] {
					s.close("ask-1", Late)
				}
			}
			s.mu.Unlock()
			if c.cut {
				s.cutStreams()
				s.wait("its end", func() bool { return len(p.got(EventAccessOver)) == 1 })
			} else if err := p.Offer(t.Context(), github); err != nil {
				t.Fatal(err)
			}
			close(hold)
			s.say("last", struct{}{}, false)
			s.wait("the last event", func() bool { return len(p.got("last")) == 1 })
			if got := p.got(EventAccessOver); len(got) != 1 || got[0] != js(Over{"ask-1", c.how}) {
				t.Errorf("its end was told as %s", got)
			}
			if len(begun) != 0 {
				t.Error("the command ran again")
			}
		})
	}
}

func TestTwoClients(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	dirs := []string{t.TempDir(), t.TempDir()}
	asked, away := make(chan struct{}), make(chan struct{})
	yes := make(chan struct{})
	offer := []Offered{{Kind: GitHub, Ask: true}}
	kinds := map[string]Kind{GitHub: token("made-up")}
	first := s.person(Options{Dir: dirs[0], Access: offer, Kinds: kinds, Confirm: func(ctx context.Context, _ Ask) bool {
		close(asked)
		<-ctx.Done()
		close(away)
		return false
	}})
	second := s.person(Options{Dir: dirs[1], Access: offer, Kinds: kinds, Confirm: func(context.Context, Ask) bool { <-yes; return true }})
	s.ask("ask-1", GitHub, "", false)
	<-asked
	close(yes)
	s.answered("ask-1")
	<-away // the first one's question goes by itself
	s.backup("sum-1", "backup one")
	for i, p := range []*person{first, second} {
		s.wait("a backup", func() bool { b, _ := os.ReadFile(filepath.Join(dirs[i], theChat, backupMark)); return len(b) > 0 })
		s.wait("the end", func() bool { return len(p.got(EventAccessOver)) == 1 })
	}
	if n := s.count("POST answer"); n != 1 {
		t.Errorf("%d answers", n)
	}
}

func TestConfirm(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	var asked atomic.Int32
	var say atomic.Bool
	say.Store(true)
	o := Options{
		Access: []Offered{{Kind: AWS, Name: "dev"}, {Kind: AWS, Name: "prod", Ask: true}, {Kind: AWS, Name: "old", Ask: true}},
		Kinds:  map[string]Kind{AWS: keys(time.Now().Add(9 * time.Hour))},
		Confirm: func(_ context.Context, a Ask) bool {
			asked.Add(1)
			if !a.Ask {
				t.Error("not marked")
			}
			return say.Load()
		}}
	p := s.person(o)
	s.ask("dev-1", AWS, "dev", false)
	if a := s.answered("dev-1"); asked.Load() != 0 || time.Until(*a.Expires) < 8*time.Hour {
		t.Errorf("asked %d times for what needs no yes; %v", asked.Load(), a.Expires)
	}
	s.ask("prod-1", AWS, "prod", false)
	s.ask("prod-2", AWS, "prod", false)
	for _, id := range []string{"prod-1", "prod-2"} { // both at once, and one question
		if a := s.answered(id); a.Refuse != "" || time.Until(*a.Expires) > MostHeld {
			t.Errorf("%s: %+v", id, a.Refuse)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times", n)
	}
	say.Store(false) // another profile is another question
	s.ask("old-1", AWS, "old", false)
	if a := s.answered("old-1"); a.Refuse != saidNo || a.Values != nil || asked.Load() != 2 {
		t.Errorf("%+v, asked %d times", a.Refuse, asked.Load())
	}
	p.Chat.mu.Lock() // the hour is over
	p.Chat.yes[thing{AWS, "prod"}] = time.Now()
	p.Chat.mu.Unlock()
	s.ask("prod-3", AWS, "prod", false)
	if a := s.answered("prod-3"); a.Refuse != saidNo {
		t.Error("a yes held after its hour")
	}
	// Another client of this chat has a yes of its own.
	p.stop()
	<-p.over
	o.Confirm = nil
	p = s.person(o)
	s.ask("prod-4", AWS, "prod", false)
	if a := s.answered("prod-4"); a.Refuse != nobody {
		t.Errorf("without Confirm: %+v", a.Refuse)
	}
	// What is not shared is refused here too, whatever fleetd lets through.
	if err := p.Offer(t.Context(), github); err != nil {
		t.Fatal(err)
	}
	s.ask("dev-2", AWS, "dev", false)
	if a := s.answered("dev-2"); a.Refuse != notShared {
		t.Errorf("not shared: %+v", a.Refuse)
	}
}

func TestBackupCut(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	dir := t.TempDir()
	p := s.person(Options{Dir: dir})
	file := filepath.Join(dir, theChat, backupFile)
	holds := func(want string) func() bool {
		return func() bool { b, _ := os.ReadFile(file); return string(b) == want }
	}
	s.backup("sum-1", "the first backup")
	s.wait("the first", holds("the first backup"))
	s.cut("half GET /backup", 2)
	s.backup("sum-2", "the second backup")
	s.wait("the first cut", func() bool { return s.count("GET /backup") >= 2 })
	if b, _ := os.ReadFile(file); string(b) != "the first backup" && string(b) != "the second backup" {
		t.Errorf("half a backup: %q", b)
	}
	s.wait("the second", holds("the second backup"))
	s.wait("its mark", func() bool {
		p.saving <- struct{}{}
		defer p.saving.leave()
		sum, _ := p.saved()
		return sum == "sum-2"
	})
	if i, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && i.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", i.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, theChat, ".new-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	n := s.count("GET /backup")
	s.cutStreams() // the next stream speaks of the same one
	s.wait("the event again", func() bool { return len(p.got(EventBackup)) == 3 })
	p.stop()
	<-p.over
	if s.count("GET /backup") != n {
		t.Error("it was fetched again")
	}
}

func TestResume(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	dir := t.TempDir()
	p := s.person(Options{Dir: dir})
	s.backup("sum-1", "the first backup")
	s.wait("the backup", func() bool { b, _ := os.ReadFile(filepath.Join(dir, theChat, backupMark)); return len(b) > 0 })

	s.become(Lost, "idle")
	s.cut("half PUT /backup", 1)
	s.cut("after POST /messages", 1)
	if err := p.Send(t.Context(), Note{Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	if len(s.put) != 1 || s.put[0] != "the first backup" || len(s.said) != 1 || s.fresh[0] {
		t.Errorf("put %q, said %q", s.put, s.said)
	}
	s.mu.Unlock()

	// The devpod goes in the moment in which a message is sent: it waits, and the client resumes by itself.
	s.become(Running, "idle")
	s.become(Lost, "queued")
	s.wait("the resume", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.put) == 2 })

	// Idle and gone is nothing to do anything for.
	s.become(Running, "idle")
	s.become(Lost, "idle")

	// The newest is on another machine.
	s.mu.Lock()
	s.newest = "sum-2"
	s.mu.Unlock()
	if err := p.Send(t.Context(), Note{Text: "and on"}); !errors.Is(err, ErrOlderBackup) {
		t.Errorf("Send = %v", err)
	}
	s.mu.Lock()
	if len(s.said) != 1 || len(s.put) != 2 {
		t.Errorf("put %d, said %q", len(s.put), s.said)
	}
	s.mu.Unlock()
	if err := p.Resume(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if err := p.Send(t.Context(), Note{Text: "and on"}); err != nil {
		t.Fatal(err)
	}

	// A machine without any.
	s.become(Lost, "idle")
	other := s.person(Options{Dir: t.TempDir()})
	if err := other.Send(t.Context(), Note{Text: "hello"}); !errors.Is(err, ErrNoBackup) {
		t.Errorf("Send = %v", err)
	}
	if err := other.Send(t.Context(), Note{Text: "hello", Fresh: true}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.said); n != 3 || !s.fresh[2] || len(s.put) != 3 {
		t.Errorf("put %d, said %q, fresh %v", len(s.put), s.said, s.fresh)
	}
}

func TestStartIsMadeOnce(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	s.cut("before POST ", 1)
	s.cut("after POST ", 1)
	c := &Client{Base: s.URL}
	h, err := c.Open(t.Context(), Options{Profile: "dev", Text: "hello"})
	if err != nil || h.ID() != theChat {
		t.Fatalf("%v", err)
	}
	if s.count("POST ") != 3 || len(s.said) != 1 {
		t.Errorf("%v made %q", s.did, s.said)
	}
	if _, err := c.Open(t.Context(), Options{Chat: "../../secrets"}); err == nil {
		t.Error("a chat's id that is a path")
	}
}

// A line that says nothing, not even a ping, is given up.
func TestSilence(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	c := &Client{Base: s.URL, silence: 200 * time.Millisecond}
	h, err := c.Open(t.Context(), Options{Chat: theChat})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go h.Stream(ctx, func(Event) {})
	s.wait("a second stream", func() bool { return s.count("GET /stream") > 1 })
}

func TestStreamEnds(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	p := s.person(Options{})
	s.become(Lost, "ended")
	if err := <-p.over; err != nil {
		t.Errorf("Stream = %v", err)
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	defer gone.Close()
	p.c.Base = gone.URL
	if err := p.Stream(t.Context(), func(Event) {}); !is(err, 404) {
		t.Errorf("Stream = %v", err)
	}
}

// Keys go to the address that was given, and to no other.
func TestNoRedirect(t *testing.T) {
	t.Parallel()
	var hit atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	defer other.Close()
	first := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer first.Close()
	c := &Client{Base: first.URL, Header: http.Header{"Authorization": {"Bearer made-up"}}}
	if err := c.call(t.Context(), "POST", "/x", Answer{Values: map[string]string{"token": "made-up"}}, nil); err == nil || hit.Load() {
		t.Errorf("err %v, followed %v", err, hit.Load())
	}
}

func TestKinds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	put := func(name, script string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put("gh", `[ "$*" = "auth token" ] && echo made-up-token`)
	if a, err := GitHubToken(t.Context(), Offered{Kind: GitHub}); err != nil || a.Values["token"] != "made-up-token" {
		t.Errorf("%v", err)
	}
	put("gh", "echo made-up-token; echo made-up-token >&2; exit 4")
	if a, err := GitHubToken(t.Context(), Offered{}); err == nil || a.Values != nil || strings.Contains(err.Error(), "made-up") {
		t.Errorf("a failed gh: %v", err)
	}
	put("gh", "echo two words")
	if _, err := GitHubToken(t.Context(), Offered{}); err == nil || strings.Contains(err.Error(), "words") {
		t.Errorf("no token: %v", err)
	}

	// The name of a profile is one argument, whatever is in it.
	profile := "a b; touch x $(id)"
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	print := func(expires string) string {
		return `[ "$1 $2 $3 $5 $6" = "configure export-credentials --profile --format process" ] && [ "$4" = 'a b; touch x $(id)' ] || exit 9
echo '{"Version":1,"AccessKeyId":"k","SecretAccessKey":"made-up","SessionToken":"t"` + expires + `}'`
	}
	put("aws", print(`,"Expiration":"`+later+`"`))
	a, err := AWSKeys(t.Context(), Offered{Kind: AWS, Name: profile})
	if err != nil || a.Values["secret_access_key"] != "made-up" || a.Values["session_token"] != "t" || a.Expires.Format(time.RFC3339) != later {
		t.Errorf("%v", err)
	}
	for _, bad := range []string{"", `,"Expiration":"2020-01-02T03:04:05Z"`} {
		put("aws", print(bad))
		if a, err := AWSKeys(t.Context(), Offered{Name: profile}); err == nil || a.Values != nil || strings.Contains(err.Error(), "made-up") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	put("wrap", `echo "{\"AccessKeyId\":\"$2\",\"SecretAccessKey\":\"s\",\"SessionToken\":\"t\",\"Expiration\":\"`+later+`\"}"`)
	if a, err := AWSFrom(func(p string) []string { return []string{"wrap", "keys", p} })(t.Context(), Offered{Name: "dev"}); err != nil || a.Values["access_key_id"] != "dev" {
		t.Errorf("another command: %v", err)
	}

	put("slow", "sleep 20 & sleep 20")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	begun := time.Now()
	if _, err := Run(ctx, "slow"); err == nil || time.Since(begun) > 5*time.Second {
		t.Errorf("a slow one: %v after %v", err, time.Since(begun))
	}
	put("much", "head -c 100000 /dev/zero")
	if _, err := Run(t.Context(), "much"); err == nil {
		t.Error("too much output was taken")
	}
	if _, err := Run(t.Context(), "no-such-command"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("no command: %v", err)
	}
}

func TestOneLine(t *testing.T) {
	if got := oneLine("a\nb\x1b[1m\tc"); got != "a b [1m c" {
		t.Errorf("%q", got)
	}
	if got := oneLine(strings.Repeat("é", 150)); len(got) > 200 || strings.Contains(got, "\uFFFD") {
		t.Errorf("%d bytes", len(got))
	}
}

func TestSweep(t *testing.T) {
	t.Parallel()
	dir, now := t.TempDir(), time.Now()
	old := now.Add(-31 * 24 * time.Hour)
	put := func(at time.Time, name string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	gone := []string{"agent-old/backup.tar.gz", "agent-old/backup.json", "agent-old/.new-1", "agent-mixed/backup.tar.gz", "agent-new/.new-2"}
	stay := []string{"agent-mixed/notes.txt", "agent-open/backup.tar.gz", "agent-open/backup.json", "Other Folder/backup.tar.gz", "backup.tar.gz"}
	for _, f := range append(gone, stay...) {
		put(old, f)
	}
	put(old, "agent-new/backup.json")
	put(now.Add(-29*24*time.Hour), "agent-new/backup.tar.gz")
	stay = append(stay, "agent-new/backup.json", "agent-new/backup.tar.gz")
	if runtime.GOOS != "windows" {
		out := t.TempDir()
		if err := os.WriteFile(filepath.Join(out, backupFile), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.Chtimes(filepath.Join(out, backupFile), old, old), os.Symlink(out, filepath.Join(dir, "agent-link"))); err != nil {
			t.Fatal(err)
		}
		stay = append(stay, "agent-link/backup.tar.gz")
	}
	sweep(dir, "agent-open", now)
	for _, f := range gone {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
	for _, f := range stay {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "agent-old")); err == nil {
		t.Error("an empty folder stays")
	}
}

// Who opens a chat keeps its backup for another 30 days.
func TestOpenRenewsItsBackup(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	dir := t.TempDir()
	file := filepath.Join(dir, theChat, backupFile)
	if !BackupUntil(dir, theChat).IsZero() || !BackupUntil(dir, "../x").IsZero() {
		t.Error("a backup that is not there")
	}
	old := time.Now().Add(-29 * 24 * time.Hour)
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("x"), 0o600), os.Chtimes(file, old, old)); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(BackupUntil(dir, theChat)); left < 23*time.Hour || left > 25*time.Hour {
		t.Errorf("%v left", left)
	}
	if _, err := (&Client{Base: s.URL}).Open(t.Context(), Options{Chat: theChat, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(BackupUntil(dir, theChat)); left < 29*24*time.Hour {
		t.Errorf("%v left after it was opened", left)
	}
}

func TestWipe(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	p := s.person(Options{})
	p.Chat.mu.Lock()
	p.Chat.yes[thing{AWS, "prod"}] = time.Now().Add(time.Hour)
	p.Chat.mu.Unlock()
	if how, err := p.Wipe(t.Context()); how != Wiped || err != nil {
		t.Errorf("%q, %v", how, err)
	}
	p.Chat.mu.Lock()
	defer p.Chat.mu.Unlock()
	if len(p.Chat.yes) != 0 {
		t.Error("a yes stays after the wipe")
	}
}
