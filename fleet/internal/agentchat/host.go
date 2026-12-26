package agentchat

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// Turn is one run of Claude Code: what it answers, and with what.
type Turn struct {
	Chat    string
	UID     int    // the chat's own user in the container
	ID      string // of the turn; started once, however often it is asked for
	Session string // the Claude Code session it makes
	Prev    string // the one it goes on from, "" for none
	Model   string
	Tools   []string
	Prompt  string
}

// Seen is how a turn is doing.
type Seen struct {
	State string // none, running, done, died
	Text  string // done: the answer
	Err   string // done: why there is none
	Limit bool   // Err is the account's quota
	Busy  bool   // Err is Claude's servers: too many requests, or a fault of theirs
	Leak  bool   // Err is a key of the agent's in the answer
}

// ErrUnready is a container that does not have the chat's files (yet, or since it was made anew).
var ErrUnready = errors.New("the chat's files are not in the container")

// Host is an agent's container, as chats use it.
type Host interface {
	Prepare(ctx context.Context, chat string, uid int, files io.Reader) error
	Start(ctx context.Context, t Turn) error
	Look(ctx context.Context, chat, turn string) (Seen, error)
	End(ctx context.Context, chat string, uid int) error
}

// Container runs chats beside an agent's own sessions, each chat as an OS user
// of its own, which owns nothing but its Claude Code state. The agent's home,
// its keys and its processes' environments are another user's; so is every
// other chat. The one credential a turn is given is the Claude login, on a
// file descriptor: it is in no file and no environment of the chat's user.
type Container struct {
	C target.Container
	// Base is where chats are kept, root's: chatBase but in tests.
	Base string
	// Wait is how many seconds a look waits for a turn to end: lookSeconds but in tests.
	Wait string
}

const (
	chatBase    = "/var/lib/fleet-chat"
	turnSeconds = "480"
	lookSeconds = "10"
	maxAnswer   = 1 << 20
)

// guard refuses every read outside the chat's folder, links resolved.
//
//go:embed guard.sh
var guard string

const prepareScript = `set -eu; umask 022
d="$1/$2"
mkdir -p -m 711 "$1"; rm -rf "$d"; mkdir -m 711 "$d"
mkdir -m 700 "$d/turns" "$d/home"; mkdir "$d/cwd"
tar -xi --no-same-owner --no-same-permissions -C "$d"
find "$d/cwd" ! -type f ! -type d -delete
chmod -R go+rX,go-w "$d/cwd"; chmod 644 "$d/brief.md"; chmod 755 "$d/guard.sh"
chown -R "$3:$3" "$d/home"
: > "$d/turns/ready"
`

// The turn's own process holds its lock: one that is free without an exit
// code is a turn that died, with the container or by itself. The login comes
// from the container's environment, which only root and the agent's user read.
const startScript = `set -eu; umask 077
d="$1/$2"; uid=$3; t="$4"; new="$5"; prev="$6"; model="$7"; tools="$8"; secs="$9"
[ -e "$d/turns/ready" ] || exit 43
cd "$d/turns"
cat > "$t.in.part"
exec 8> start.lock; flock 8
[ ! -e "$t.started" ] || exit 0
mv "$t.in.part" "$t.in"
set -- -p --output-format json --tools "$tools" --allowedTools "$tools" --permission-mode dontAsk --setting-sources "" \
  --strict-mcp-config --disable-slash-commands --session-id "$new" --append-system-prompt-file "$d/brief.md" \
  --settings "{\"permissions\":{\"deny\":[\"Read(//proc/**)\",\"Read(//sys/**)\",\"Read(~/**)\"]},\"hooks\":{\"PreToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"$d/guard.sh '$d/cwd' '$tools' || exit 2\"}]}]}}"
[ -z "$model" ] || set -- "$@" --model "$model"
[ -z "$prev" ] || set -- "$@" --resume "$prev" --fork-session
claude=$(command -v claude)
exec 9> "$t.lock"; flock 9
: > "$t.started"
D="$d" T="$t" U="$uid" S="$secs" C="$claude" setsid sh -c '
  code=0
  cd "$D/cwd"
  printf %s "${CLAUDE_CODE_OAUTH_TOKEN:-}" | {
    exec 3<&0
    timeout -k 10 "$S" setpriv --reuid "$U" --regid "$U" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all \
      env -i PATH="$PATH" HOME="$D/home" CLAUDE_CONFIG_DIR="$D/home/.claude" LANG=C.UTF-8 DISABLE_AUTOUPDATER=1 \
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 CLAUDE_CODE_MAX_RETRIES=1 CLAUDE_CODE_DISABLE_FILE_MENTIONS=1 CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3 \
      "$C" "$@" < "$D/turns/$T.in" > "$D/turns/$T.out" 2> "$D/turns/$T.err" 8>&- 9>&-
  } || code=$?
  echo "$code" > "$D/turns/$T.code.part"; mv "$D/turns/$T.code.part" "$D/turns/$T.code"
' sh "$@" < /dev/null > /dev/null 2>&1 8>&- &
`

const lookScript = `d="$1/$2/turns"; t="$3"
[ -e "$d/$t.started" ] || { echo none; exit 0; }
if [ ! -e "$d/$t.code" ]; then
  if ! flock -w "$5" "$d/$t.lock" true; then echo running; exit 0; fi
  [ -e "$d/$t.code" ] || { echo died; exit 0; }
fi
# The last line: an answer with one of the container's own keys in it stays here.
for k in "${CLAUDE_CODE_OAUTH_TOKEN:-}" "${FLEET_TOKEN:-}" "${FLEET_AGENT_KEY:-}" "${FLEET_SANDBOX_KEY:-}" "${GH_TOKEN:-}" "${GITHUB_TOKEN:-}" "${ANTHROPIC_API_KEY:-}"; do
  [ "${#k}" -lt 8 ] && continue
  if printf '%s\n' "$k" | grep -qF -f - "$d/$t.out" "$d/$t.err" 2>/dev/null; then echo leak; exit 0; fi
done
echo "done $(cat "$d/$t.code")"
if [ -s "$d/$t.out" ]; then head -c "$4" "$d/$t.out"; else head -c 2000 "$d/$t.err"; fi
`

const endScript = `d="$1/$2"
pkill -KILL -U "$3" 2>/dev/null
find /tmp /var/tmp /dev/shm -maxdepth 1 -uid "$3" -exec rm -rf {} + 2>/dev/null
rm -rf "$d"
`

func (h Container) sh(ctx context.Context, stdin io.Reader, script string, args ...string) ([]byte, error) {
	base := h.Base
	if base == "" {
		base = chatBase
	}
	return h.C.RootIn(ctx, stdin, append([]string{"sh", "-c", script, "sh", base}, args...)...)
}

func (h Container) Prepare(ctx context.Context, chat string, uid int, files io.Reader) error {
	_, err := h.sh(ctx, files, prepareScript, chat, strconv.Itoa(uid))
	return err
}

func (h Container) Start(ctx context.Context, t Turn) error {
	_, err := h.sh(ctx, strings.NewReader(t.Prompt), startScript, t.Chat, strconv.Itoa(t.UID), t.ID, t.Session, t.Prev, t.Model,
		strings.Join(t.Tools, ","), turnSeconds)
	if e := (interface{ ExitCode() int })(nil); errors.As(err, &e) && e.ExitCode() == 43 {
		return ErrUnready
	}
	return err
}

func (h Container) Look(ctx context.Context, chat, turn string) (Seen, error) {
	b, err := h.sh(ctx, nil, lookScript, chat, turn, strconv.Itoa(maxAnswer), cmp.Or(h.Wait, lookSeconds))
	if err != nil {
		return Seen{}, err
	}
	head, rest, _ := strings.Cut(string(b), "\n")
	state, code, _ := strings.Cut(strings.TrimSpace(head), " ")
	switch state {
	case "none", "running", "died":
		return Seen{State: state}, nil
	case "leak":
		return Seen{State: "done", Leak: true, Err: "the answer had a key of the agent's own in it: it was kept back"}, nil
	case "done":
		return parseAnswer(code, rest), nil
	}
	return Seen{}, fmt.Errorf("the container said %.80q of a turn", head)
}

// parseAnswer reads claude -p --output-format json.
func parseAnswer(code, out string) Seen {
	var r struct {
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
		Status  int    `json:"api_error_status"`
	}
	s := Seen{State: "done"}
	if json.Unmarshal([]byte(out), &r) == nil && !r.IsError && code == "0" && strings.TrimSpace(r.Result) != "" {
		s.Text = r.Result
		return s
	}
	s.Err = strings.TrimSpace(r.Result)
	if s.Err == "" {
		s.Err = strings.TrimSpace(out)
	}
	if len(s.Err) > 500 {
		s.Err = s.Err[:500]
	}
	low := strings.ToLower(s.Err)
	// The CLI says of the servers' own limit that it is "not your usage limit".
	s.Limit = strings.Contains(low, "limit") && !strings.Contains(low, "not your usage limit") &&
		(strings.Contains(low, "usage") || strings.Contains(low, "hit your") || strings.Contains(low, "reached"))
	s.Busy = !s.Limit && (r.Status == 429 || r.Status >= 500 || strings.Contains(low, "not your usage limit"))
	s.Err = fmt.Sprintf("claude ended with %s: %s", code, s.Err)
	return s
}

func (h Container) End(ctx context.Context, chat string, uid int) error {
	_, err := h.sh(ctx, nil, endScript, chat, strconv.Itoa(uid))
	return err
}
