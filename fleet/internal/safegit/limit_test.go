package safegit

import (
	"os"
	"strings"
	"testing"
	"time"
)

type slowWriter struct {
	b   strings.Builder
	nap time.Duration
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.nap)
	return w.b.Write(p)
}

// What git wrote is passed on whole to a reader slower than the quiet a held
// pipe is given up after; a pipe that is only held is given up.
func TestPumpEndsAHeldPipeAndNeverCutsASlowReader(t *testing.T) {
	t.Parallel()
	const quiet = 150 * time.Millisecond
	r, held, err := os.Pipe() // held stays open: a grandchild has it
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer held.Close()
	want := strings.Repeat("0123456789abcdef", 60<<10/16)
	if _, err := held.WriteString(want); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	close(ended)
	w := &slowWriter{nap: 3 * quiet}
	done := make(chan error, 1)
	go func() { done <- pump(w, r, ended, quiet) }()
	time.Sleep(quiet) // while w is slow with the first part
	_, _ = held.WriteString("tail")
	select {
	case err := <-done:
		if err != nil || w.b.String() != want+"tail" {
			t.Fatalf("%d bytes of %d, %v", w.b.Len(), len(want)+4, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pump waits for ever on a held pipe")
	}
}

// The command ends while pump waits for more on a pipe somebody holds.
func TestPumpWakesFromAHeldPipe(t *testing.T) {
	t.Parallel()
	r, held, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer held.Close()
	ended, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- pump(&slowWriter{}, r, ended, 50*time.Millisecond) }()
	time.Sleep(100 * time.Millisecond) // it is in its read
	close(ended)
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(3 * time.Second):
		t.Error("pump still waits")
	}
}

func TestALimitFitsWhatGitDoes(t *testing.T) {
	t.Parallel()
	for args, want := range map[string]time.Duration{
		"status --porcelain": lookLimit, "ls-remote origin": lookLimit, "-c a.b=c push -q origin x": moveLimit,
		"fetch": moveLimit, "clone x": moveLimit, "add -A": treeLimit, "worktree remove /x": treeLimit, "": lookLimit,
	} {
		if got := limitOf(strings.Fields(args)); got != want {
			t.Errorf("git %s: %v, want %v", args, got, want)
		}
	}
}
