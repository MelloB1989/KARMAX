package desk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// How often a transcript that is followed is looked at, and how long one
// process of its user's does so.
const (
	growEvery = 200 * time.Millisecond
	growFor   = 10 * time.Second
)

// grownScript ends once the user's transcript $1 is longer than $2 bytes, or
// after $3 looks. fleetd cannot end what sudo runs: it closes stdin instead.
const grownScript = `exec 3<&0
( cat <&3; kill $$ ) > /dev/null 2>&1 & gone=$!
id=$1; n=$2; i=$3
while [ "$i" -gt 0 ]; do
  set -- "$HOME"/.claude/projects/*/"$id".jsonl
  s=$(stat -L -c %s "$1" 2>/dev/null) || s=0
  [ "$s" -le "$n" ] || break
  sleep 0.2; i=$((i-1))
done
kill "$gone" 2>/dev/null; exit 0`

// TranscriptGrown returns once a session's transcript is longer than size,
// after a while in any case, or when ctx ends. As a session's own user it is
// one process, not one a look, and takes no place of the calls that user has.
func (m *Manager) TranscriptGrown(ctx context.Context, user, id string, size int64) error {
	if !sessionID.MatchString(id) || size < 0 {
		return invalidf("transcript %q from %d", id, size)
	}
	if user == "" {
		for end := time.Now().Add(growFor); time.Now().Before(end); {
			if path := m.transcriptPath(id); path != "" {
				if fi, err := os.Stat(path); err == nil && fi.Size() > size {
					return nil
				}
			}
			if err := pause(ctx, growEvery); err != nil {
				return err
			}
		}
		return nil
	}
	stdin, hold, err := os.Pipe()
	if err != nil {
		return err
	}
	defer stdin.Close()
	defer hold.Close()
	defer context.AfterFunc(ctx, func() { hold.Close() })()
	_, err = bounded(ctx, m.sudoArgv(user, "/bin/sh", "-c", grownScript, "sh", id, strconv.FormatInt(size, 10), strconv.Itoa(int(growFor/growEvery))), stdin, 1<<10)
	return err
}

// beforeScript prints where it begins, and then at most $3 bytes of the
// transcript $1 of the user's that end at byte $2, at its end when that is
// below 0; 3 is none there.
const beforeScript = `n=$2; l=$3; set -- "$HOME"/.claude/projects/*/"$1".jsonl; [ -f "$1" ] || exit 3
s=$(stat -L -c %s "$1") || exit 1
{ [ "$n" -ge 0 ] && [ "$n" -le "$s" ]; } || n=$s
a=$((n-l)); [ "$a" -ge 0 ] || a=0
echo "$a"; tail -c +"$((a+1))" "$1" | head -c "$((n-a))"`

// TranscriptBefore is at most limit bytes of a session's transcript that end
// at byte to, or at its end when to is below 0 or beyond it, and the byte they
// begin at; os.ErrNotExist when there is none.
func (m *Manager) TranscriptBefore(ctx context.Context, user, id string, to int64, limit int) (b []byte, from int64, err error) {
	if !sessionID.MatchString(id) || limit <= 0 {
		return nil, 0, invalidf("transcript %q before %d", id, to)
	}
	if user != "" {
		out, err := m.runAsUpTo(ctx, limit+32, user, nil, beforeScript, id, strconv.FormatInt(to, 10), strconv.Itoa(limit))
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 3 {
			return nil, 0, fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
		}
		if err != nil {
			return nil, 0, err
		}
		head, b, _ := bytes.Cut(out, []byte{'\n'})
		if from, err = strconv.ParseInt(string(head), 10, 64); err != nil {
			return nil, 0, fmt.Errorf("transcript %s: %w", id, err)
		}
		return b, from, nil
	}
	path := m.transcriptPath(id)
	if path == "" {
		return nil, 0, fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	if to < 0 || to > fi.Size() {
		to = fi.Size()
	}
	if from = max(0, to-int64(limit)); from == to {
		return nil, from, nil
	}
	b, err = m.TranscriptFrom(ctx, "", id, from, int(to-from))
	return b, from, err
}

// TranscriptEnd is at most the last limit bytes of a session's transcript, none when there is none.
func (m *Manager) TranscriptEnd(ctx context.Context, user, id string, limit int) ([]byte, error) {
	b, err := m.transcriptTail(ctx, user, id, limit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}
