package desk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// What a member of a chat group can make in a folder of theirs never runs in
// the desk, nor stops it.

const member = "friend@example.com"

// tmux expands a start folder as a format, and #(…) in one is a shell command of the server's.
func TestAFoldersNameIsNoTmuxFormat(t *testing.T) {
	t.Parallel()
	d, _ := sayDesk(t)
	mark, base := filepath.Join(t.TempDir(), "ran"), t.TempDir()
	d.Env = append(d.Env, "REVIEW_MARK="+mark)
	d.create(fleetapi.DeskCreate{Name: "a", Dir: base})
	for i, name := range []string{"#(echo x > ${REVIEW_MARK})", "##(echo x > ${REVIEW_MARK})", "#{pane_id}", "a#", "a##b", "#[b]", "##[b", "#S,#}", "%H"} {
		dir := filepath.Join(base, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		s := d.create(fleetapi.DeskCreate{Name: "s" + string(rune('a'+i)), Dir: dir})
		eventually(t, "the session in "+name, func() bool {
			return d.tmux("display-message", "-p", "-t", "="+s.Name+":", "#{pane_start_path}") == dir
		})
	}
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the folder's name ran as a shell command in the desk's tmux server")
	}
}

// The folder that was checked is the one used, to its last space.
func TestASessionStartsInTheFolderThatWasChecked(t *testing.T) {
	t.Parallel()
	d, _ := sayDesk(t)
	base, out := t.TempDir(), t.TempDir()
	os.Mkdir(filepath.Join(base, "x "), 0o755)
	os.Symlink(out, filepath.Join(base, "x"))
	if s := d.create(fleetapi.DeskCreate{Name: "a", Dir: filepath.Join(base, "x "), Owner: member}); s.Dir != filepath.Join(base, "x ") {
		t.Fatalf("checked %q, started in %q", filepath.Join(base, "x "), s.Dir)
	}
}

// A pipe where git keeps a file: nobody writes to it, and the list does not wait for them.
func TestAPipeForGitDoesNotHangTheDesk(t *testing.T) {
	t.Parallel()
	d, _ := sayDesk(t)
	base := t.TempDir()
	d.create(fleetapi.DeskCreate{Name: "a", Dir: base, Owner: member})
	fifo := filepath.Join(base, ".git")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	d.branches.m = nil
	done := make(chan struct{})
	go func() { d.List(context.Background(), 0); trustRoot(base); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		for range 2 {
			if f, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil { // let it go
				f.Close()
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("the list hangs, holding the desk's lock")
	}
}

// A path or a title says nothing of another session, nor of one that is not there.
func TestAPathAndATitleForgeNoSession(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	base := t.TempDir()
	dir := filepath.Join(base, "x\nforged\t9\t1\t80\t/dev/pts/0\nvictim\t9\t1\t80\t/dev/pts/0\t/forged\tforged\n")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	d.create(fleetapi.DeskCreate{Name: "victim", Dir: "~/code/api"})
	moves := "cd '" + dir + "'; printf '\\033]2;t\\tforged\\t9\\033\\\\'; exec sleep 600"
	if err := d.started(context.Background(), "member", base, nil, []string{"/bin/sh", "-c", moves}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the member's move", func() bool {
		return strings.Contains(d.tmux("display-message", "-p", "-t", "=member:", "#{pane_current_path}"), "forged")
	})
	live, err := d.panes(context.Background())
	if err != nil || len(live) != 2 {
		t.Fatalf("%+v %v", live, err)
	}
	if v := live["victim"]; v.clients != 0 || v.pid == 1 || v.cwd != filepath.Join(d.home, "code", "api") {
		t.Errorf("the victim: %+v", v)
	}
	if m := live["member"]; m.pid <= 1 || m.cwd != "" {
		t.Errorf("the member: %+v", m)
	}
	if _, err := d.Create(context.Background(), fleetapi.DeskCreate{Dir: dir}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a start in a folder with a line end in its name: %v", err)
	}
}

// A .git may point anywhere: no line of another file is a branch or a commit.
func TestABranchIsNoOtherFile(t *testing.T) {
	t.Parallel()
	dir, secret := t.TempDir(), filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("s3cret-value-of-the-operator\n"), 0o600)
	os.Mkdir(filepath.Join(dir, ".git"), 0o755)
	head := filepath.Join(dir, ".git", "HEAD")
	os.Symlink(secret, head)
	if b := gitBranch(dir); b != "" {
		t.Errorf("the branch is %q", b)
	}
	os.Remove(head)
	os.WriteFile(head, []byte("ref: refs/heads/a\x1b[2Jb\n"), 0o600)
	if b := gitBranch(dir); hasControl(b) || b == "" {
		t.Errorf("the branch is %q", b)
	}
}

// A user whose files or processes never answer holds up their own calls alone.
func TestAUserWhoNeverAnswersDoesNotHoldTheDesk(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	sudo := filepath.Join(t.TempDir(), "sudo")
	testexec.WriteScript(t, sudo, "#!/bin/sh\nexec sleep 600\n")
	d.create(fleetapi.DeskCreate{Name: "op", Dir: "~/code"})
	d.Sudo = sudo
	d.mu.Lock()
	r := d.st.Sessions[0]
	r.Name, r.User = "member", leadUser
	if err := d.started(context.Background(), r.Name, r.Dir, nil, []string{"sleep", "600"}); err != nil {
		t.Fatal(err)
	}
	d.st.Sessions = append(d.st.Sessions, r)
	d.mu.Unlock()
	for range 3 {
		began := time.Now()
		if n := len(d.list(0)); n != 2 || time.Since(began) > 3*time.Second {
			t.Fatalf("%d sessions after %s", n, time.Since(began))
		}
	}
}

func TestBounded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := bounded(ctx, []string{"/bin/sh", "-c", "sleep 60"}, nil, 10); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one that does not end: %v", err)
	}
	began := time.Now()
	if out, err := bounded(context.Background(), []string{"/bin/sh", "-c", "yes"}, nil, 1<<20); err == nil || len(out) > 1<<20 || time.Since(began) > 10*time.Second {
		t.Errorf("one that says too much: %d bytes, %v, after %s", len(out), err, time.Since(began))
	}
	var g userGates
	leave, err := g.enter(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	leave(context.DeadlineExceeded)
	if _, err := g.enter(context.Background(), "a"); err == nil {
		t.Error("asked again at once after a call that did not end")
	}
	if _, err := g.enter(context.Background(), "b"); err != nil {
		t.Errorf("another user: %v", err)
	}
}

// Whether a message may be said is asked last, and one that may not leaves nothing behind.
func TestSayAsksRightBeforeThePaste(t *testing.T) {
	t.Parallel()
	d, got := sayDesk(t)
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code"})
	no := errors.New("no more")
	if err := d.Say(context.Background(), "chat-1", "one", func() error { return no }); !errors.Is(err, no) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.Say(ctx, "chat-1", "two", func() error { cancel(); return nil }); err != nil { // its sender goes after the paste
		t.Fatal(err)
	}
	eventually(t, "the second message alone", func() bool { return typed(got) == "\x1b[200~two \x1b[201~\r" })
}

func TestCreateAsksRightBeforeTheStart(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	no := errors.New("no more")
	if _, err := d.Create(context.Background(), fleetapi.DeskCreate{Dir: "~/code", Ready: func() error { return no }}); !errors.Is(err, no) || len(d.list(0)) != 0 {
		t.Fatalf("%v, %v", err, d.list(0))
	}
}

// A chat's title takes nobody's messages: `fleetctl tell` goes to the desk's own of that label.
func TestAChatsTitleIsNoAddress(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	var to []string
	d.Relay = func(_ context.Context, peer, _, _ string) error { to = append(to, peer); return nil }
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code/api", Label: "deploy", Owner: member})
	if err := d.Tell(context.Background(), "deploy", "x", "the key is"); !errors.Is(err, ErrNoSession) || len(to) > 0 {
		t.Fatalf("%v, told %q", err, to)
	}
}

// After a boot the operator's sessions come back whatever a member's user does; a member's own come once that user answered.
func TestAUserWhoNeverAnswersDoesNotHoldTheDesksReturn(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	gate, sudo := filepath.Join(t.TempDir(), "go"), filepath.Join(t.TempDir(), "sudo")
	testexec.WriteScript(t, sudo, "#!/bin/sh\nshift 5\nwhile [ ! -e '"+gate+"' ]; do sleep 0.1; done\nexec \"$@\"\n")
	d.create(fleetapi.DeskCreate{Name: "op", Dir: "~/code"})
	d.mu.Lock()
	r := d.st.Sessions[0]
	r.Name, r.User, r.Owner = "member", leadUser, member
	d.st.Sessions = append(d.st.Sessions, r)
	d.save()
	d.mu.Unlock()
	d.tmux("kill-server")
	d.boot = "boot-2"
	d.restart()
	d.Sudo = sudo
	running := func() (names string) {
		for _, s := range d.list(0) {
			if s.Running {
				names += s.Name + " "
			}
		}
		return names
	}
	began := time.Now()
	if got := running(); got != "op " || time.Since(began) > 5*time.Second {
		t.Fatalf("after %s: %q runs", time.Since(began), got)
	}
	if n := len(d.list(0)); n != 2 {
		t.Fatalf("%d sessions: the member's is lost", n)
	}
	os.WriteFile(gate, nil, 0o600)
	eventually(t, "the member's session", func() bool { return running() == "op member " })
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.st.Boot != "boot-2" {
		t.Errorf("the boot is %q", d.st.Boot)
	}
}
