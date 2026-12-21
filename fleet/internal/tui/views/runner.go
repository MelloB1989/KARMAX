package views

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// LocalRunner runs a view's command on the machine running the TUI, in Dir
// (the current dir when empty), keeping at most MaxOutput of its output: for
// the demo and tests only, as the TUI runs commands through fleetd.
type LocalRunner struct{ Dir string }

func (l LocalRunner) Run(ctx context.Context, view string, argv []string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = l.Dir
	out, stderr := &capped{max: MaxOutput}, &capped{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = out, stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("timed out after %s", timeout)
		}
		if s := strings.TrimSpace(firstLine(stderr.b.String())); s != "" {
			return nil, fmt.Errorf("%v: %s", err, s)
		}
		return nil, err
	}
	if out.over {
		return nil, fmt.Errorf("output is larger than %d MiB", MaxOutput>>20)
	}
	return out.b.Bytes(), nil
}

// capped keeps the first max bytes written to it.
type capped struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); len(p) > room {
		c.b.Write(p[:max(0, room)])
		c.over = true
		return len(p), nil
	}
	return c.b.Write(p)
}

// FleetdRunner runs project's view commands through fleetd, on its machine,
// once the operator approved each one.
func FleetdRunner(c fleetapi.ViewRunClient, project string) CommandRunner {
	return fleetdRunner{c: c, project: project}
}

type fleetdRunner struct {
	c       fleetapi.ViewRunClient
	project string
}

func (f fleetdRunner) Run(ctx context.Context, view string, argv []string, timeout time.Duration) ([]byte, error) {
	res, err := f.c.ViewRun(ctx, fleetapi.ViewRun{Project: f.project, View: view, Argv: argv, Timeout: min(timeout, fleetapi.ViewRunMax)})
	if err != nil {
		return nil, err
	}
	switch res.State {
	case fleetapi.ViewRunOK:
	case fleetapi.ViewRunWaiting, fleetapi.ViewRunDenied:
		return nil, &ApprovalError{Command: res.Command, Approval: res.Approval, Denied: res.State == fleetapi.ViewRunDenied, Note: res.Note}
	default:
		return nil, fmt.Errorf("fleetd answered %q", res.State)
	}
	if res.Error != "" {
		return nil, errors.New(res.Error)
	}
	return res.Output, nil
}

// ApprovalError is a command fleetd will not run yet: waiting for the
// operator's approval, or denied.
type ApprovalError struct {
	Command  string
	Approval int64
	Denied   bool
	Note     string
}

func (e *ApprovalError) Error() string {
	if e.Denied {
		return fmt.Sprintf("the operator denied this view's command (approval %d)", e.Approval)
	}
	return "waiting for the operator's approval of this view's command"
}
