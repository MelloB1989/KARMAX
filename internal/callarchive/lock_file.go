//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package callarchive

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// staleLock is how old a lock file may be before it is taken to be left by a crash.
const staleLock = time.Hour

// lockDir holds an exclusive lock file on the archive so the daemon and the CLI never sweep at once.
func lockDir(ctx context.Context, dir string, wait time.Duration) (func(), error) {
	path := filepath.Join(dir, lockFile+".held")
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if st, serr := os.Stat(path); serr == nil && time.Since(st.ModTime()) > staleLock {
			_ = os.Remove(path)
			continue
		}
		if !os.IsExist(err) {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, ErrBusy
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
