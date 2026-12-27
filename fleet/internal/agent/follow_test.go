package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

type heard struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (h *heard) Write(p []byte) (int, error) { h.mu.Lock(); defer h.mu.Unlock(); return h.b.Write(p) }
func (h *heard) String() string              { h.mu.Lock(); defer h.mu.Unlock(); return h.b.String() }

// The scripts, on this machine in a home of the test's own.
func TestATranscriptIsFollowed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "a-made-up-token")
	t.Setenv("GH_TOKEN", "short")
	dir := filepath.Join(home, ".claude/projects/-work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &Agent{Name: "agent-01", C: target.Container{}}
	h := &heard{}
	if err := a.Follow(t.Context(), "none", -1, 10, h); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("none: %v", err)
	}
	for _, s := range []string{"", "../x", "a b", "$(id)", "-rf", "*", "a/b"} {
		if err := a.Follow(t.Context(), s, -1, 10, h); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q: %v", s, err)
		}
		if _, err := a.Range(t.Context(), s, 0, 10); err == nil {
			t.Errorf("%q is read", s)
		}
	}
	file := filepath.Join(dir, "s1.jsonl")
	add := func(s string) {
		f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	add("0123456789first\n")
	until := func(h *heard, want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !strings.HasSuffix(h.String(), want); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("heard %q, want %q", h, want)
			}
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- a.Follow(ctx, "s1", -1, 6, h) }()
	until(h, "a-made-up-token\n\n10 16\nfirst\n")
	add("second\n")
	until(h, "first\nsecond\n")
	if strings.Contains(h.String(), "short") {
		t.Errorf("a key too short to look for: %q", h)
	}
	runs := func() bool { return exec.Command("pgrep", "-f", file).Run() == nil }
	if !runs() {
		t.Error("no tail is there")
	}
	stop()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("it does not end")
	}
	for end := time.Now().Add(10 * time.Second); runs(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a tail stays behind")
		}
	}
	for from, want := range map[int64]string{16: "16 23\nsecond\n", 99: "17 23\necond\n"} { // from where it was; from beyond the end
		h := &heard{}
		ctx, stop := context.WithCancel(t.Context())
		go func() { ended <- a.Follow(ctx, "s1", from, 6, h) }()
		until(h, "\n\n"+want)
		stop()
		<-ended
	}
	if b, err := a.Range(t.Context(), "s1", 10, 8); err != nil || string(b) != "first\nse" {
		t.Errorf("%q %v", b, err)
	}
	if _, err := a.Range(t.Context(), "s2", 0, 8); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("none: %v", err)
	}
}

// When fleetd goes, the pipe to the script closes, and the tail with it.
func TestFollowingEndsWithItsStdin(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude/projects/-work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s9.jsonl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", followScript, "sh", "s9", "-1", "100")
	cmd.Env = append(os.Environ(), "HOME="+home)
	in, _ := cmd.StdinPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	in.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("it stays")
	}
}
