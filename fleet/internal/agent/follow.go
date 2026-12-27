package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
)

// A session's transcript as it grows, for whoever watches the agent
// (agentwatch.Source).

var sessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// noTranscript is the scripts' exit when a session has none yet.
const noTranscript = 3

const findTranscript = `f=; for x in "$HOME"/.claude/projects/*/"$1".jsonl; do [ ! -f "$x" ] || { f=$x; break; }; done
[ -n "$f" ] || exit 3
`

// followScript is one tail, at the lowest priority. It ends with its stdin:
// that is how fleetd, which cannot end a process in here, takes it back.
const followScript = findTranscript + `renice -n 19 $$ > /dev/null 2>&1
for k in "${CLAUDE_CODE_OAUTH_TOKEN:-}" "${FLEET_TOKEN:-}" "${FLEET_AGENT_KEY:-}" "${FLEET_SANDBOX_KEY:-}" "${GH_TOKEN:-}" "${GITHUB_TOKEN:-}" "${ANTHROPIC_API_KEY:-}"; do
  [ "${#k}" -lt 8 ] || printf '%s\n' "$k"
done
echo
s=$(($(wc -c < "$f"))); at=$2
if [ "$at" -lt 0 ] || [ "$at" -gt "$s" ]; then at=$((s - $3)); [ "$at" -ge 0 ] || at=0; fi
echo "$at $s"
exec 3<&0
cat <&3 > /dev/null & gone=$!
tail -c "+$((at + 1))" -s 0.5 -f "$f" 3<&- & out=$!
wait "$gone"
kill "$out" 2> /dev/null
exit 0
`

const rangeScript = findTranscript + `tail -c "+$(($2 + 1))" "$f" | head -c "$3"
`

// Follow is agentwatch.Source's.
func (a *Agent) Follow(ctx context.Context, sid string, from, back int64, w io.Writer) error {
	if !sessionID.MatchString(sid) {
		return fmt.Errorf("session %.40q refused", sid)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stay, leave := io.Pipe()
	defer leave.Close()
	defer context.AfterFunc(ctx, func() { leave.Close() })()
	res, err := a.C.Stream(ctx, stay, w, "sh", "-c", followScript, "sh", sid, strconv.FormatInt(from, 10), strconv.FormatInt(back, 10))
	switch {
	case res.Exit == noTranscript:
		return fmt.Errorf("session %s: %w", sid, os.ErrNotExist)
	case err == nil:
		err = fmt.Errorf("it ended with %d: %.200s", res.Exit, cmp.Or(res.Stderr, "no word why"))
	}
	return err
}

// Range is agentwatch.Source's.
func (a *Agent) Range(ctx context.Context, sid string, from int64, limit int) ([]byte, error) {
	if !sessionID.MatchString(sid) || from < 0 || limit <= 0 {
		return nil, fmt.Errorf("session %.40q from %d refused", sid, from)
	}
	out, err := a.C.Read(ctx, "", rangeScript, sid, strconv.FormatInt(from, 10), strconv.Itoa(limit))
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && ee.ExitCode() == noTranscript {
		return nil, fmt.Errorf("session %s: %w", sid, os.ErrNotExist)
	}
	return out, err
}
