package target

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"time"
)

const (
	// readMin is the least time a read gets in the container, however little
	// its caller has left; readMax is its time when the caller set no deadline.
	readMin = 5 * time.Second
	readMax = 10 * time.Minute
	// readLocked is flock's exit when another holds the lock.
	readLocked = 75
)

// ErrReadRunning is a read not started because the last one of its kind still
// runs in the container.
var ErrReadRunning = errors.New("the last read of this kind still runs there; not started again beside it")

// readScript runs a script ($3, with its $0 and arguments after it) for at
// most $2 seconds, and only while nothing else holds the lock $1 ("" is no
// lock). timeout ends its own process group: TERM, then KILL 5 s later. It
// stops waiting once its child is gone, though, so the shell between them
// outlives the TERM and kills what of the group ignored it. flock keeps the
// lock to itself (-o): a process the script leaves behind does not hold it.
// Without a timeout command (macOS) the script runs as it is.
const readScript = `l=$1 n=$2; shift 2
command -v timeout >/dev/null 2>&1 || exec sh -c "$@"
set -- timeout -k 5 "$n" sh -c 'trap "sleep 1; kill -9 0" TERM; sh -c "$@"; exit $?' sh "$@"
if [ -n "$l" ] && command -v flock >/dev/null 2>&1; then set -- flock -n -o -E 75 "$l" "$@"; fi
exec "$@"`

// ReadArgv is the command, inside a container, that runs a script which only
// reads and ends it there after limit: killing the docker client does not.
// lock is a file no other container shares, or "" for none.
func ReadArgv(limit time.Duration, lock, script string, args ...string) []string {
	return append([]string{"sh", "-c", readScript, "sh", lock, strconv.Itoa(int(limit / time.Second)), script, "sh"}, args...)
}

// ReadLimit is the time left to ctx's deadline, at least readMin.
func ReadLimit(ctx context.Context) time.Duration {
	d, ok := ctx.Deadline()
	if !ok {
		return readMax
	}
	return max(time.Until(d), readMin).Truncate(time.Second)
}

// Read is Sh for a script that only reads: it ends in the container by ctx's
// deadline, all it started with it, and never runs beside another that holds
// the same lock. Never use it for a script that must not be cut short.
func (c Container) Read(ctx context.Context, lock, script string, args ...string) ([]byte, error) {
	limit := ReadLimit(ctx)
	at := time.Now()
	out, err := c.Run(ctx, ReadArgv(limit, lock, script, args...)...)
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		err = ReadErr(ee.ExitCode(), time.Since(at), limit, err)
	}
	return out, err
}

// ReadErr names what a ReadArgv command's exit means; any other is err.
func ReadErr(exit int, took, limit time.Duration, err error) error {
	switch {
	case exit == readLocked:
		return ErrReadRunning
	case exit == 124, exit == 137 && took >= limit:
		return fmt.Errorf("the read did not end in %v and was stopped in the container: %w", limit, context.DeadlineExceeded)
	}
	return err
}
