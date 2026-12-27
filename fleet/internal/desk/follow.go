package desk

import (
	"context"
	"io"
	"os"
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

// TranscriptEnd is at most the last limit bytes of a session's transcript.
func (m *Manager) TranscriptEnd(ctx context.Context, user, id string, limit int) ([]byte, error) {
	if !sessionID.MatchString(id) || limit <= 0 {
		return nil, invalidf("transcript %q", id)
	}
	if user != "" {
		return m.runAsUpTo(ctx, limit, user, nil, `set -- "$2" "$HOME"/.claude/projects/*/"$1".jsonl; [ -f "$2" ] || exit 0; tail -c "$1" "$2"`, id, strconv.Itoa(limit))
	}
	path := m.transcriptPath(id)
	if path == "" {
		return nil, nil
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.NewSectionReader(f, max(0, fi.Size()-int64(limit)), int64(limit)))
}
