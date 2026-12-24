package resources

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/internal/safety"
)

// ExecRunner runs a probe in place for a local host and over ssh for the
// rest. ssh runs in batch mode: key authentication only, never a prompt, and
// a host that would ask for a password, or whose key is not yet known,
// counts as unreachable.
type ExecRunner struct {
	// ConnectTimeout bounds the ssh handshake. Zero is five seconds.
	ConnectTimeout time.Duration
}

func (r ExecRunner) Run(ctx context.Context, h Host, script string) (string, error) {
	var cmd *exec.Cmd
	if h.Local() {
		cmd = safety.Command(ctx, "sh", "-s")
	} else {
		ct := r.ConnectTimeout
		if ct <= 0 {
			ct = 5 * time.Second
		}
		cmd = safety.Command(ctx, "ssh",
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout="+strconv.Itoa(int(ct.Seconds())),
			h.SSH, "sh", "-s")
	}
	ownGroup(cmd)
	// After the context ends, the group is killed; this bounds the wait for
	// pipes a straggler still holds.
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewBufferString(script)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("no answer: %w", ctx.Err())
		}
		// ssh's stderr comes back for the log line; Monitor classifies it and
		// never shows it to the model.
		if msg := firstLine(errb.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return out.String(), nil
}
