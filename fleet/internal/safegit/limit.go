package safegit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

// How long git may take for a script (HelperEnv), by what it does. Past its
// limit it is asked to stop, then killed (stopGrace).
const (
	// lookLimit is for a git that only reads (status, rev-list, ls-remote):
	// what the box allows one too. Seconds, on a big repo's cold cache.
	lookLimit = BoxTimeout
	// treeLimit is for a git that hashes, writes or deletes a whole work tree
	// (add, worktree remove): gigabytes, on a slow disk.
	treeLimit = 10 * time.Minute
	// moveLimit is for a git that moves a repo's objects over the network
	// (push, fetch, clone): many minutes for a big one. It is under the 20
	// minutes fleetd gives a whole script, which can so still say why it kept
	// the worktree.
	moveLimit = 15 * time.Minute
)

const (
	// stopGrace is how long a git asked to stop has to remove its lock files
	// and temporary packs; it is done in well under a second unless its disk
	// is stuck. A lock it leaves when killed is nobody's here to remove.
	stopGrace = 10 * time.Second
	// boxGrace is the same for docker's client, which writes nothing here.
	boxGrace = time.Second
	// boxKilled is the exit code of a command the box's limit ended (boxScript).
	boxKilled = 137
	// boxLate is what docker may add to the box's own limit on a command.
	boxLate = 30 * time.Second
	// pipeQuiet is how long a git's output is still read after its end with
	// nothing coming: something it started may hold the pipe for ever.
	pipeQuiet = 5 * time.Second
)

// How long docker may take to look after the box: a hung one must not hold
// every git. The box's image is on this machine already.
const (
	dockerLook  = 20 * time.Second // inspect, answered from memory
	dockerStart = 2 * time.Minute  // rm -f and run, on a busy disk
)

// LimitError is a command stopped because it ran past its limit.
type LimitError struct {
	What  string // "git status in /home/op/code/slate"
	Limit time.Duration
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s did not end in %v and was stopped", e.What, e.Limit)
}

// cut is a limit, or Options.MaxTime when that is set and shorter.
func cut(d time.Duration) time.Duration {
	if m := current().MaxTime; m > 0 {
		return min(d, m)
	}
	return d
}

// limitOf is the limit on git args.
func limitOf(args []string) time.Duration {
	sub := subcommand(args)
	switch {
	case slices.Contains([]string{"push", "fetch", "clone", "pull"}, sub):
		return moveLimit
	case slices.Contains([]string{"add", "worktree", "write-tree", "update-index", "commit-tree", "checkout", "reset", "unpack-objects"}, sub):
		return treeLimit
	}
	return lookLimit
}

// subcommand is args' git command, past its -c pairs.
func subcommand(args []string) string {
	for len(args) > 1 && args[0] == "-c" {
		args = args[2:]
	}
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// pump copies from to w until from's end. Once ended is closed (the command
// that writes from is gone) it reads what is left, and gives up when nothing
// comes for quiet: a slow w never cuts it short. The error is w's.
func pump(w io.Writer, from *os.File, ended <-chan struct{}, quiet time.Duration) error {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ended:
			_ = from.SetReadDeadline(time.Now().Add(quiet)) // wakes a read under way
		case <-done:
		}
	}()
	buf := make([]byte, 64<<10)
	for {
		n, err := from.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			return nil
		}
		select {
		case <-ended:
			if err != nil && n == 0 {
				return nil
			}
			_ = from.SetReadDeadline(time.Now().Add(quiet))
		default:
		}
	}
}
