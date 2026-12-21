package gitdiff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// DefaultTimeout bounds each git command when the context has no deadline.
const DefaultTimeout = 30 * time.Second

// gitCmd is the command line every call starts from: safegit's, no color,
// paths unquoted but for the bytes that need it.
func gitCmd(ctx context.Context, dir string, env []string, args ...string) (*exec.Cmd, error) {
	full := append([]string{"-c", "core.quotepath=false", "-c", "color.ui=false"}, args...)
	return safegit.Command(ctx, dir, append([]string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"}, env...), full...)
}

// bound is ctx with DefaultTimeout when it has no deadline of its own.
func bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, DefaultTimeout)
}

// run is git's output, trimmed of its last newline.
func run(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	ctx, cancel := bound(ctx)
	defer cancel()
	var out, errb bytes.Buffer
	cmd, err := gitCmd(ctx, dir, env, args...)
	if err != nil {
		return "", err
	}
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", gitErr(ctx, args, errb.String(), err)
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

// runCapped is git's output up to max bytes; cut is set when there was more
// (git is then stopped).
func runCapped(ctx context.Context, dir string, env []string, max int, args ...string) (out []byte, cut bool, err error) {
	ctx, cancel := bound(ctx)
	defer cancel()
	var errb bytes.Buffer
	cmd, err := gitCmd(ctx, dir, env, args...)
	if err != nil {
		return nil, false, err
	}
	cmd.Stderr = &errb
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	out, err = io.ReadAll(io.LimitReader(pipe, int64(max)+1))
	if len(out) > max {
		out, cut = out[:max], true
		cancel()
	}
	werr := cmd.Wait()
	if cut {
		return out, true, nil
	}
	if err == nil {
		err = werr
	}
	if err != nil {
		return nil, false, gitErr(ctx, args, errb.String(), err)
	}
	return out, false, nil
}

func gitErr(ctx context.Context, args []string, stderr string, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("git %s: timed out", args[0])
	}
	if msg := strings.TrimSpace(stderr); msg != "" {
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		return fmt.Errorf("git %s: %s", args[0], msg)
	}
	return fmt.Errorf("git %s: %w", args[0], err)
}
