package desk

import (
	"context"
	"fmt"
	"io"
	"time"
)

// filesTimeout bounds a script that takes in an attached file, when its caller sets no time.
const filesTimeout = 2 * time.Minute

// RunShell runs a script as a session's OS user, "" for the desk's own, with
// that user's HOME; args are $1…. fleetd lays attached files down with it. It
// has the time that ctx has, and goes past the gate of the user's other calls:
// one that is slow keeps nobody from that user's sessions.
func (m *Manager) RunShell(ctx context.Context, user string, stdin io.Reader, script string, args ...string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, filesTimeout)
		defer cancel()
	}
	argv := append([]string{"/bin/sh", "-c", script, "sh"}, args...)
	if user == "" {
		return bounded(ctx, append([]string{"/usr/bin/env", "HOME=" + m.Home}, argv...), stdin, asUserOut)
	}
	leave, err := m.laying.enter(ctx, user)
	if err != nil {
		return nil, err
	}
	defer leave(nil)
	until, _ := ctx.Deadline()
	out, err := bounded(ctx, m.sudoArgvFor(time.Until(until), user, argv...), stdin, asUserOut)
	if err != nil {
		return out, fmt.Errorf("as %s: %w", user, err)
	}
	return out, nil
}
