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
	Effort  string // "" for the model's own
	Tools   []string
	Prompt  string
	Files   string // the sum of the profile's files it reads: others are laid out anew

	notes string // from memory, for the prompt
}

// Seen is how a turn is doing.
type Seen struct {
	State string // none, running, done, died
	Text  string // done: the answer
	Err   string // done: why there is none
	Limit bool   // Err is the account's quota
	Busy  bool   // Err is Claude's servers: too many requests, or a fault of theirs
	Quiet bool   // Err is that it ended well and said nothing
	Leak  bool   // Err is a key of the agent's in the answer
}

// ErrUnready is a container that does not have the chat's files (yet, or since it was made anew), or has those of a profile that changed.
var ErrUnready = errors.New("the chat's files are not in the container")

// Host is an agent's container, as chats use it.
type Host interface {
	Prepare(ctx context.Context, chat string, uid int, files io.Reader) error
	Start(ctx context.Context, t Turn) error
	Look(ctx context.Context, chat, turn string) (Seen, error)
	// End stops what a chat runs and takes its files away.
	End(ctx context.Context, chat string) error
}

// ErrTaken is a user id that another chat's folder in the container has: one of
// a ledger that is lost. Highest is the highest any folder there has.
type ErrTaken struct{ Highest int }

func (e ErrTaken) Error() string {
	return fmt.Sprintf("another chat's folder has this user id; the highest there is %d", e.Highest)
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
	// Where the container has what the scripts use: rootPath, workDir, imageClaude and imageSum but in tests.
	Path, Work, Claude, Sum string
}

const (
	chatBase    = "/var/lib/fleet-chat"
	turnSeconds = "480"
	lookSeconds = "10"
	maxAnswer   = 1 << 20

	// rootPath has only folders that root alone writes to. The image's own PATH
	// begins with the agent's ~/go/bin and ~/.local/bin, and its /usr/local/bin
	// belonged to the agent's user too: what is planted there would run as root.
	rootPath    = "/usr/sbin:/usr/bin:/sbin:/bin"
	workDir     = "/work"
	imageClaude = "/usr/local/lib/node_modules/@anthropic-ai/claude-code/bin/claude.exe"
	// imageSum is the sha256 of imageClaude, as the image's build wrote it down; older images have none.
	imageSum = "/opt/fleet/claude.sha256"
)

// closedTo looks as the chat's user, for what the modes along a path come to
// only the kernel says: the code and the mirrors are the host's folders.
const closedTo = `# closed ends the script when a folder of the agent's work can be opened by a chat's user.
closed() {
  for p in "${FLEET_CODE:-}" "${FLEET_MIRROR_DIR:-}"; do
    [ -n "$p" ] || continue
    c=0
    timeout -k 1 10 setpriv --reuid "$1" --regid "$1" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all \
      env -i PATH="$PATH" sh -c 'cd "$1" || ls "$1"' sh "$p" < /dev/null > /dev/null 2>&1 || c=$?
    if [ "$c" = 0 ] || [ "$c" -ge 124 ]; then # it can, or it is not known
      echo "$p can be opened by any user of the container: close it to others (chmod o-rwx)" >&2; exit 44
    fi
  done
}
`

// guard refuses every read outside the chat's folder, links resolved.
//
//go:embed guard.sh
var guard string

// Claude Code runs from a copy of root's own, for the agent's user could change
// the image's between the check and the run. The check is made from within the
// folder: it and the two above are root's, so nobody else changes what is in them.
const prepareScript = closedTo + `set -eu; umask 022
d="$1/$2"; uid=$3; work="$4"; claude="$5"; sum="$6"; bin="$1/bin"
if [ -d "$work" ]; then
  chmod o-rwx "$work" || :
  [ -z "$(find "$work" -maxdepth 0 -perm /007 2>&1)" ] || { echo "$work is open to everybody in the container, and cannot be closed" >&2; exit 1; }
fi
closed "$uid"
mkdir -p -m 711 "$1" "$bin"
cd "${claude%/*}"; name="./${claude##*/}"
[ -z "$(find . .. ../.. "$name" -maxdepth 0 \( ! -uid "$(id -u)" -o -perm /022 \) 2>&1)" ] ||
  { echo "claude is not run: $claude, or a folder it is in, is not root's own" >&2; exit 1; }
[ -x "$name" ] || { echo "claude is not run: $claude is no program" >&2; exit 1; } # a checkout's files are root's too
if [ "$(stat -c %s:%Y "$name")" != "$(stat -c %s:%Y "$bin/claude" 2>/dev/null)" ]; then
  find "$bin" -name 'claude.*' -cmin +60 -delete
  new="$bin/claude.$$"
  cp -p "$name" "$new" || { rm -f "$new"; exit 1; }
  if [ -e "$sum" ] && [ "$(head -c 64 "$sum")" != "$(sha256sum < "$new" | head -c 64)" ]; then
    rm -f "$new"; echo "claude is not run: $claude is not the one the image was made with" >&2; exit 1
  fi
  mv -f "$new" "$bin/claude"
fi
cd "$1"
# One at a time from the look for the user id until the folder has it.
exec 9> "$1/uid.lock"
flock -w 20 9 || { echo "another chat's files are being laid out" >&2; exit 1; }
if [ -n "$(find "$1" -mindepth 2 -maxdepth 2 -name home -uid "$uid" ! -path "$d/home")" ]; then
  top=$(find "$1" -mindepth 2 -maxdepth 2 -name home -printf '%U\n' | sort -n | tail -n 1)
  exec 9>&-
  cat > /dev/null
  echo "taken $top"; exit 0
fi
rm -rf "$d"; mkdir -m 700 "$d"
mkdir -m 700 "$d/turns" "$d/home"; chown "$uid:$uid" "$d/home"; mkdir "$d/cwd"
exec 9>&-
tar -xi --no-same-owner --no-same-permissions -C "$d"
find "$d/cwd" ! -type f ! -type d -delete
chmod -R go+rX,go-w "$d/cwd"; chmod 644 "$d/brief.md"; chmod 755 "$d/guard.sh"
chown "0:$uid" "$d"; chmod 710 "$d"
echo "$uid" > "$d/turns/ready"
`

// The turn's own process holds its lock: one that is free without an exit
// code is a turn that died, with the container or by itself. The login comes
// from the container's environment, which only root and the agent's user read.
const startScript = closedTo + `set -eu; umask 077
d="$1/$2"; uid=$3; t="$4"; new="$5"; prev="$6"; model="$7"; tools="$8"; secs="$9"; size="${10}"; want="${11}"; effort="${12}"; claude="$1/bin/claude"
[ "$(cat "$d/turns/ready" 2>/dev/null)" = "$uid" ] && [ -x "$claude" ] && [ "$(cat "$d/profile.sum" 2>/dev/null)" = "$want" ] || exit 43
closed "$uid"
cd "$d/turns"
part="$t.in.part.$$"
cat > "$part"
[ "$(wc -c < "$part")" -eq "$size" ] || { rm -f "$part"; echo "the prompt came in part" >&2; exit 1; }
exec 8> start.lock; flock 8
[ ! -e "$t.started" ] || { rm -f "$part"; exit 0; }
mv "$part" "$t.in"
set -- -p --output-format stream-json --verbose --include-partial-messages --tools "$tools" --allowedTools "$tools" --permission-mode dontAsk --setting-sources "" \
  --strict-mcp-config --disable-slash-commands --session-id "$new" --append-system-prompt-file "$d/brief.md" \
  --settings "{\"permissions\":{\"deny\":[\"Read(//proc/**)\",\"Read(//sys/**)\",\"Read(~/**)\"]},\"hooks\":{\"PreToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"timeout -k 1 20 $d/guard.sh '$d/cwd' '$tools' || exit 2\"}]}]}}"
[ -z "$model" ] || set -- "$@" --model "$model"
[ -z "$effort" ] || set -- "$@" --effort "$effort"
[ -z "$prev" ] || set -- "$@" --resume "$prev" --fork-session
[ ! -e "$d/mcp.sh" ] || set -- "$@" --mcp-config "{\"mcpServers\":{\"fleet\":{\"command\":\"/bin/sh\",\"args\":[\"$d/mcp.sh\",\"$d/commands.json\"]}}}"
exec 9> "$t.lock"; flock 9
: > "$t.out" # there before anybody follows it: Claude Code's first line may take seconds
: > "$t.started"
D="$d" T="$t" U="$uid" S="$secs" C="$claude" setsid sh -c '
  code=0
  cd "$D/cwd"
  printf %s "${CLAUDE_CODE_OAUTH_TOKEN:-}" | {
    exec 3<&0
    echo 800 > /proc/self/oom_score_adj || : # when memory ends, it goes before the work of the agent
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
# What is said on the way is no result: a turn cut short has its reason in .err.
if grep -v '^{"type":"\(system\|assistant\|user\|stream_event\|rate_limit_event\)"' "$d/$t.out" > "$d/$t.end" 2>/dev/null; then
  tail -n 1 "$d/$t.end" | head -c "$4"
else head -c 2000 "$d/$t.err"; fi
`

// tailScript says what a turn writes until it is over, or until its stdin
// ends: that is how fleetd, which cannot end a process in here, takes it back.
const tailScript = `d="$1/$2/turns"; t="$3"
[ -e "$d/$t.started" ] || exit 1
for k in "${CLAUDE_CODE_OAUTH_TOKEN:-}" "${FLEET_TOKEN:-}" "${FLEET_AGENT_KEY:-}" "${FLEET_SANDBOX_KEY:-}" "${GH_TOKEN:-}" "${GITHUB_TOKEN:-}" "${ANTHROPIC_API_KEY:-}"; do
  [ "${#k}" -lt 8 ] || printf '%s\n' "$k"
done
echo
exec 3<&0
cat <&3 > /dev/null & gone=$!
tail -n +1 -s 0.1 -f "$d/$t.out" & out=$!
flock "$d/$t.lock" sh -c 'kill "$@"' sh "$gone" "$out" > /dev/null 2>&1 & over=$!
wait "$gone"
kill "$out" "$over" 2>/dev/null
exit 0
`

// Whose the folder is says which user's processes and files go: never the agent's.
const endScript = `d="$1/$2"
uid=$(stat -c %u "$d/home" 2>/dev/null) || uid=0
if [ "$uid" -gt "$3" ]; then
  for u in "$uid" "$((uid + 1000000000))"; do # the chat's, and its commands' (commandScript)
    pkill -KILL -U "$u" 2>/dev/null
    find /tmp /var/tmp /dev/shm -maxdepth 1 -uid "$u" -exec rm -rf {} + 2>/dev/null
  done
fi
rm -rf "$d"
`

func (h Container) sh(ctx context.Context, stdin io.Reader, script string, args ...string) ([]byte, error) {
	return h.C.RootIn(ctx, stdin, h.argv(script, args...)...)
}

func (h Container) argv(script string, args ...string) []string {
	script = "PATH=" + cmp.Or(h.Path, rootPath) + "; export PATH\n" + script
	return append([]string{"/bin/sh", "-c", script, "sh", cmp.Or(h.Base, chatBase)}, args...)
}

func (h Container) Prepare(ctx context.Context, chat string, uid int, files io.Reader) error {
	out, err := h.sh(ctx, files, prepareScript, chat, strconv.Itoa(uid), cmp.Or(h.Work, workDir), cmp.Or(h.Claude, imageClaude), cmp.Or(h.Sum, imageSum))
	if open := unclosed(err); open != nil {
		return open
	}
	if top, ok := strings.CutPrefix(string(out), "taken "); ok && err == nil {
		n, err := strconv.Atoi(strings.TrimSpace(top))
		if err != nil {
			return fmt.Errorf("the highest user id: %w", err)
		}
		return ErrTaken{n}
	}
	return err
}

func (h Container) Start(ctx context.Context, t Turn) error {
	_, err := h.sh(ctx, strings.NewReader(t.Prompt), startScript, t.Chat, strconv.Itoa(t.UID), t.ID, t.Session, t.Prev, t.Model,
		strings.Join(t.Tools, ","), turnSeconds, strconv.Itoa(len(t.Prompt)), t.Files, t.Effort)
	if open := unclosed(err); open != nil {
		return open
	}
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
	return ParseSeen(b)
}

// ParseSeen reads what a look's script says of a turn: its state, and below it the end of what Claude Code wrote.
func ParseSeen(b []byte) (Seen, error) {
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

// parseAnswer reads the last line of claude -p --output-format stream-json.
func parseAnswer(code, out string) Seen {
	var r struct {
		Type    string `json:"type"`
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
		Status  int    `json:"api_error_status"`
	}
	s := Seen{State: "done"}
	if json.Unmarshal([]byte(out), &r) == nil && !r.IsError && code == "0" && strings.TrimSpace(r.Result) != "" {
		s.Text = r.Result
		return s
	}
	s.Quiet = code == "0" && r.Type == "result" && !r.IsError && strings.TrimSpace(r.Result) == ""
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

// Tail is Tailer's. The keys it begins with are for the check alone.
func (h Container) Tail(ctx context.Context, chat, turn string, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stay, leave := io.Pipe()
	defer leave.Close()
	defer context.AfterFunc(ctx, func() { leave.Close() })()
	res, err := h.C.RootStream(ctx, stay, w, h.argv(tailScript, chat, turn)...)
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("following a turn ended with %d: %.200s", res.Exit, res.Stderr)
	}
	return err
}

func (h Container) End(ctx context.Context, chat string) error {
	_, err := h.sh(ctx, nil, endScript, chat, strconv.Itoa(firstUID))
	return err
}
