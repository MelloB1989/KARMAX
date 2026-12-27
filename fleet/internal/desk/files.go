package desk

import (
	"context"
	"io"
	"time"
)

// filesTimeout bounds a script that takes in one attached file.
const filesTimeout = 2 * time.Minute

// RunShell runs a script as a session's OS user, "" for the desk's own, with that
// user's HOME; args are $1…. fleetd lays attached files down with it.
func (m *Manager) RunShell(ctx context.Context, user string, stdin io.Reader, script string, args ...string) ([]byte, error) {
	if user != "" {
		return m.runAs(ctx, user, stdin, script, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, filesTimeout)
	defer cancel()
	return bounded(ctx, append([]string{"/usr/bin/env", "HOME=" + m.Home, "/bin/sh", "-c", script, "sh"}, args...), stdin, asUserOut)
}
