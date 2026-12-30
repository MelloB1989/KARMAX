package agentchat

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

// The commands of a profile. The model asks for one through mcp.sh, which runs
// as the chat's user, has no secret and only leaves a request in the chat's
// folder. fleetd takes it from there, checks it against the profile, and runs
// the program in the container as another user, with what is lent in that
// program's environment alone. A secret is opened when a turn first needs it,
// is held in fleetd's memory, and is dropped with the turn.

const (
	// commandSeconds is how long a command may run.
	commandSeconds = 60
	// maxOutput is how much of what it prints the model is given.
	maxOutput = 64 << 10
	maxCall   = 64 << 10
	// minLent is the shortest secret that is lent: a shorter one cannot be told from other text.
	minLent = 8
	// blanked stands where a command printed what it was lent.
	blanked = "[left out]"
)

//go:embed mcp.sh
var mcp string

// Call is what the model asks of a command.
type Call struct {
	ID   string   `json:"-"`
	Name string   `json:"name"`
	Args []string `json:"args"`
	bad  error
	lost bool // taken before, by a fleetd or a look that is gone
}

// Output is what a command printed, on both its outputs, and how it ended.
type Output struct {
	Text string
	Code string
	Cut  bool
}

// lent is what a turn has been given.
type lent struct {
	turn   string
	values map[string][]byte // secret → value
	keys   keys
}

func (r running) key() string { return r.ID + " " + r.Agent }

// namesOf are the names of the profile's tools as Claude Code has them, its commands too.
func namesOf(p custom.Profile) []string {
	out := slices.Clone(p.ToolsOf())
	for _, n := range slices.Sorted(maps.Keys(p.Commands)) {
		out = append(out, "mcp__fleet__"+n)
	}
	if p.HasMore() {
		out = append(out, "mcp__fleet__"+custom.OpenRepo)
	}
	return out
}

// commandFiles are what mcp.sh is laid out with, and what the brief says of it.
func commandFiles(p custom.Profile) (list, brief string) {
	type tool struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Input       map[string]any `json:"inputSchema"`
		Meta        map[string]any `json:"_meta"`
	}
	tools := []tool{}
	ask := false
	for _, n := range slices.Sorted(maps.Keys(p.Commands)) {
		c := p.Commands[n]
		if n == AskTool && len(c.Run) == 0 {
			ask = true
			tools = append(tools, tool{n, c.About, askInput, map[string]any{}})
			continue
		}
		about := cmp.Or(c.About, "Runs "+strings.Join(c.Run, " ")+" and answers with what it prints.")
		if c.Args == "" {
			about += " It takes no arguments."
		} else {
			about += " args, joined by a space, must match " + c.Args + " as a whole; no argument has a space or starts with a dash."
		}
		tools = append(tools, tool{n, about, map[string]any{"type": "object", "additionalProperties": false,
			"properties": map[string]any{"args": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}},
			// Beyond a size of its own Claude Code puts an answer into a file, which the guard keeps from the model.
			map[string]any{"anthropic/maxResultSizeChars": maxOutput + 1000}})
	}
	names := slices.DeleteFunc(namesOf(p)[len(p.ToolsOf()):], func(n string) bool { return ask && n == "mcp__fleet__"+AskTool })
	if len(p.Commands) > 1 || len(p.Commands) == 1 && !ask {
		brief = "\n\nBeside the tools for files you have " + strings.Join(names, ", ") +
			". They run apart from you, with access of their own that you cannot see or use in another way.\n"
	}
	if ask {
		brief += askBrief
	}
	if p.HasMore() {
		tools = append(tools, tool{custom.OpenRepo, openAbout, map[string]any{"type": "object", "additionalProperties": false,
			"properties": map[string]any{"args": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 2}}},
			map[string]any{"anthropic/maxResultSizeChars": maxOutput + 1000}})
		brief += moreBrief
	}
	b, _ := json.Marshal(tools)
	return string(b), brief
}

const (
	openAbout = "Opens a repository in your folder, to read it with Read, Grep and Glob. Without args it answers with the list of those you can open. args is [name]; when too many are open, [name, name of one that is put away for it]."
	moreBrief = "\n\nThere may be more repositories than those in your folder. The tool mcp__fleet__open_repo without args lists the ones you can open, and with a name it lays that one out in your folder. Ask for the list when a question is about something that your folder does not have.\n"
)

// serveCalls answers what a turn asks of its commands until the turn is over. It is safe to ask for again.
func (m *Manager) serveCalls(ctx context.Context, c Chat) {
	if p := m.withOwn(m.Config().Profiles[c.Profile]); len(p.Commands) == 0 && !p.HasMore() {
		return
	}
	h, ok := m.Host(c.Turn.Agent).(PoolHost)
	if !ok {
		return
	}
	at := c.ID + " " + c.Turn.key()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.serving[at] {
		return
	}
	m.serving[at] = true
	m.calls.Add(1)
	go func() {
		defer m.calls.Done()
		defer func() {
			m.mu.Lock()
			delete(m.serving, at)
			m.mu.Unlock()
		}()
		for ctx.Err() == nil && m.runs(c) {
			began := time.Now()
			lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			call, err := h.Call(lctx, c.ID)
			cancel()
			if err != nil || call.ID == "" {
				if time.Since(began) < time.Second { // it did not wait
					select {
					case <-ctx.Done():
					case <-time.After(time.Second):
					}
				}
				continue
			}
			text := m.call(ctx, h, c, call)
			if !m.runs(c) {
				return
			}
			actx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := h.Answer(actx, c.ID, call.ID, text); err != nil {
				m.Log("chat %s: the result of a command did not get to %s: %v", c.ID, c.Turn.Agent, err)
				select { // it is found again, as lost
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
			cancel()
		}
	}()
}

// runs says that a turn is still the chat's.
func (m *Manager) runs(c Chat) bool {
	x, ok := m.Get(c.ID)
	return ok && x.Turn != nil && x.Turn.key() == c.Turn.key()
}

// call runs one command and answers with what the model is told.
func (m *Manager) call(ctx context.Context, h PoolHost, c Chat, call Call) string {
	p := m.withOwn(m.Config().Profiles[c.Profile])
	x, ok := p.Commands[call.Name]
	switch {
	case call.lost:
		return "No answer came: it may have run. Ask again if you still need it."
	case call.bad != nil:
		return "Refused: the request was not understood."
	case !m.May(c):
		return "Refused: the person has no right to this chat now."
	case call.Name == custom.OpenRepo && p.HasMore():
		return m.openRepo(ctx, h, c, call.Args)
	case !ok:
		return "Refused: there is no such command."
	}
	if len(x.Run) == 0 && call.Name == RecallTool {
		return m.recall(ctx, c, call.Args)
	}
	if len(x.Run) == 0 && call.Name == RememberTool {
		return m.remember(ctx, c, call.Args)
	}
	if len(x.Run) == 0 && call.Name == AskTool {
		return m.ask(c, call.Args)
	}
	if err := x.Takes(call.Args); err != nil {
		m.Log("chat %s: command %s refused: %v", c.ID, call.Name, err)
		return "Refused: " + err.Error() + "."
	}
	env, k := map[string][]byte{}, m.keysOf(c.ID)
	for _, v := range slices.Sorted(maps.Keys(x.Secret)) {
		b, err := m.lend(c, x.Secret[v])
		if err != nil {
			m.Log("chat %s: command %s did not run, %s was not lent: %v", c.ID, call.Name, x.Secret[v], err)
			return "It did not run: its access is not there now. The operator can see why in the log."
		}
		env[v] = b
		k = append(slices.Clone(k), forms(string(b))...) // the turn's own are gone when it ends before the command
	}
	ctx, cancel := context.WithTimeout(ctx, (commandSeconds+30)*time.Second)
	defer cancel()
	out, err := h.Command(ctx, c.ID, c.Turn.ID, env, append(slices.Clone(x.Run), call.Args...))
	if err != nil {
		m.Log("chat %s: command %s on %s: %s", c.ID, call.Name, c.Turn.Agent, k.clean(err.Error()))
		return "It did not run. The operator can see why in the log."
	}
	m.Log("chat %s: command %s on %s ended with %s", c.ID, call.Name, c.Turn.Agent, out.Code)
	text := k.clean(out.Text)
	if out.Cut { // the end may have the beginning of a secret
		text = text[:k.safe(text)] + "\n(cut here: it printed more)"
	}
	switch out.Code {
	case "0":
	case "124", "137":
		text += fmt.Sprintf("\n(stopped: it may run for %d seconds)", commandSeconds)
	default:
		text += "\n(it ended with " + out.Code + ")"
	}
	return text
}

// lend is a secret for the turn that asks, and for no longer.
func (m *Manager) lend(c Chat, secret string) ([]byte, error) {
	at := c.Turn.key()
	m.mu.Lock()
	b, had := m.lent[c.ID].values[secret]
	had = had && m.lent[c.ID].turn == at
	m.mu.Unlock()
	if had {
		return b, nil
	}
	if m.Lend == nil {
		return nil, errors.New("there are no secrets here")
	}
	if err := m.lending(c.ID, at, secret); err != nil { // before it is opened: a restart must know of it
		return nil, err
	}
	b, err := m.open(c, secret)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if x := m.chats[c.ID]; x == nil || x.Turn == nil || x.Turn.key() != at {
		return nil, errTurnOver
	}
	l := lent{turn: at, values: map[string][]byte{secret: b}, keys: forms(string(b))}
	if was := m.lent[c.ID]; was.turn == at {
		maps.Copy(l.values, was.values)
		l.keys = append(l.keys, was.keys...)
	}
	m.lent[c.ID] = l
	return b, nil
}

var errTurnOver = errors.New("the turn is over")

// open is a secret's value from fleetd.
func (m *Manager) open(c Chat, secret string) ([]byte, error) {
	b, err := m.Lend(c, secret)
	if err != nil {
		return nil, err
	}
	if b = bytes.TrimSpace(b); len(b) < minLent {
		return nil, fmt.Errorf("it is under %d bytes, too short to keep out of an answer", minLent)
	}
	return b, nil
}

// lending files the name of a secret with the turn that is given it.
func (m *Manager) lending(chat, at, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[chat]
	if c == nil || c.Turn == nil || c.Turn.key() != at {
		return errTurnOver
	}
	if slices.Contains(c.Turn.Lent, secret) {
		return nil
	}
	x, t := *c, *c.Turn
	t.Lent = append(slices.Clone(t.Lent), secret)
	x.Turn = &t
	return m.save(x)
}

// lentBefore opens again what the turns that run were lent by a fleetd that is
// gone, to know it in their answers. One that does not open any more leaves the
// turn's answer unknown, and it is kept back. m.mu is held, or nobody else has m.
func (m *Manager) lentBefore() {
	for _, c := range m.chats {
		if c.Turn == nil || len(c.Turn.Lent) == 0 || !c.Ended.IsZero() {
			continue
		}
		l := lent{turn: c.Turn.key(), values: map[string][]byte{}}
		for _, s := range c.Turn.Lent {
			b, err := []byte(nil), errors.New("there are no secrets here")
			if m.Lend != nil {
				b, err = m.open(*c, s)
			}
			if err != nil {
				m.Log("chat %s: what its turn was lent (%s) is not known any more, so its answer is kept back: %v", c.ID, s, err)
				l.keys = append(l.keys, unknown)
				continue
			}
			l.values[s] = b
			l.keys = append(l.keys, forms(string(b))...)
		}
		m.lent[c.ID] = l
	}
}

// takeBack drops what was lent for a turn that is not c's any more. m.mu is held.
func (m *Manager) takeBack(c *Chat) {
	if l, ok := m.lent[c.ID]; ok && (c.Turn == nil || c.Turn.key() != l.turn) {
		delete(m.lent, c.ID)
	}
}

// keysOf are the secrets a chat's turn was lent, as they may stand in a text.
func (m *Manager) keysOf(chat string) keys {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lent[chat].keys
}

type keys []string

// unknown is a secret that cannot be told from other text: every text may have it.
const unknown = ""

// forms are a secret as written, each line of a long one, and as base64
// (wherever in a text it began), hex or part of an address would have it.
func forms(secret string) (out keys) {
	parts := []string{secret}
	for l := range strings.Lines(secret) {
		if l = strings.TrimSpace(l); len(l) >= 20 && l != secret {
			parts = append(parts, l)
		}
	}
	for _, p := range parts {
		out = append(out, p, url.QueryEscape(p), url.PathEscape(p), hex.EncodeToString([]byte(p)))
		if j, err := json.Marshal(p); err == nil {
			out = append(out, string(j[1:len(j)-1]))
		}
		for off := range 3 {
			b := append(make([]byte, off), p...)
			for _, e := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
				s := e.EncodeToString(b)
				if off > 0 {
					s = s[off+1:] // these have bits of what stood before
				}
				if len(b)%3 != 0 {
					s = s[:len(s)-1] // and this one of what follows
				}
				if len(s) >= minLent {
					out = append(out, s)
				}
			}
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	slices.SortStableFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// in says that a text has one of them.
func (k keys) in(text string) bool {
	return slices.ContainsFunc(k, func(s string) bool { return strings.Contains(text, s) })
}

// clean is a text without them.
func (k keys) clean(text string) string {
	if slices.Contains(k, unknown) {
		return blanked
	}
	for _, s := range k {
		text = strings.ReplaceAll(text, s, blanked)
	}
	return text
}

// safe is how much of a text that goes on can be shown: none of what may be the beginning of one.
func (k keys) safe(text string) int {
	n := len(text)
	for _, s := range k {
		for l := min(len(s)-1, len(text)); l > len(text)-n; l-- {
			if strings.HasSuffix(text, s[:l]) {
				n = len(text) - l
				break
			}
		}
	}
	return n
}

// callScript waits for a request that mcp.sh left, and takes it: one is run
// once at most. The commands of a turn come one after the other, so one that is
// taken and has no answer as the next is asked for was lost on the way.
const callScript = asChat + `as 25 'cd "$HOME/calls" 2>/dev/null || { sleep 1; exit 0; }
for f in *.taken; do
  if [ -f "$f" ] && [ ! -L "$f" ]; then echo "lost ${f%.taken}"; exit 0; fi
done
n=0; while [ "$n" -lt "$1" ]; do
  for f in *.req; do
    if [ -f "$f" ] && [ ! -L "$f" ]; then
      t="${f%.req}.taken"; mv -f "$f" "$t"
      echo "${f%.req}"; head -c "$2" "$t"; exit 0
    fi
  done
  n=$((n+1)); sleep 0.1
done' sh "$3" "$4" < /dev/null
`

const answerScript = asChat + `as 25 'cd "$HOME/calls"; cat > "$1.part"; mv -f "$1.part" "$1.res"; rm -f "$1.taken"' sh "$3"
`

// The program runs as a user of its own, whose number no other user has, in a
// folder of its own. What it is lent comes on stdin and is in no argument
// and no file. It is in one environment, the program's own, set by the exec that
// starts it: gh and its like take a token from nowhere else, and what a process
// was started with stays in its /proc/<pid>/environ, for root and that user, until
// it ends. When the turn ends before it, it is
// killed. Its last line is how it ended.
const commandScript = asChat + `t="$3"; secs="$4"; size="$5"; shift 5
u=$((uid + 1000000000))
w=$(mktemp -d /tmp/fleet-call.XXXXXXXX); chown "$u:$u" "$w"
code="$d/turns/$t.call"
( flock "$d/turns/$t.lock" true; pkill -KILL -U "$u" ) < /dev/null > /dev/null 2>&1 &
watch=$!
{
  c=0
  (cd "$w"; exec env -i PATH="$PATH" HOME="$w" LANG=C.UTF-8 \
    setpriv --reuid "$u" --regid "$u" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all \
      env timeout -k 5 "$secs" sh -c '
        all=
        while read -r n v; do v=$(printf %s "$v" | base64 -d); eval "$n=\$v"; all="$all $n"; done
        [ -z "$all" ] || export $all
        unset n v all; exec "$@" < /dev/null' sh "$@" 2>&1) || c=$?
  echo "$c" > "$code"
} | head -c "$size"
kill "$watch" 2>/dev/null || :
pkill -KILL -U "$u" 2>/dev/null || :
find /tmp /var/tmp /dev/shm -maxdepth 1 -uid "$u" -exec rm -rf {} + 2>/dev/null || :
rm -rf "$w"
printf '\n%s' "$(cat "$code" 2>/dev/null)"; rm -f "$code"
`

func (h Container) Call(ctx context.Context, chat string) (Call, error) {
	polls := "100"
	if h.Wait == "0" {
		polls = "1"
	}
	b, err := h.ready(h.sh(ctx, nil, callScript, chat, polls, strconv.Itoa(maxCall+1)))
	if err != nil {
		return Call{}, err
	}
	id, req, _ := strings.Cut(string(b), "\n")
	id, lost := strings.CutPrefix(id, "lost ")
	if id == "" {
		return Call{}, nil
	}
	if strings.Trim(id, "0123456789-") != "" || len(id) > 60 {
		return Call{}, fmt.Errorf("a request with a name that mcp.sh does not give")
	}
	c := Call{ID: id, lost: lost}
	if lost {
		return c, nil
	}
	if len(req) > maxCall {
		c.bad = errors.New("too long")
	} else if err := json.Unmarshal([]byte(req), &c); err != nil {
		c.bad = err
	}
	return c, nil
}

func (h Container) Command(ctx context.Context, chat, turn string, env map[string][]byte, argv []string) (Output, error) {
	var in bytes.Buffer
	for n, v := range env {
		fmt.Fprintf(&in, "%s %s\n", n, base64.StdEncoding.EncodeToString(v))
	}
	b, err := h.ready(h.sh(ctx, &in, commandScript, append([]string{chat, turn, strconv.Itoa(commandSeconds), strconv.Itoa(maxOutput + 1)}, argv...)...))
	if err != nil {
		return Output{}, err
	}
	i := bytes.LastIndexByte(b, '\n')
	if i < 0 {
		return Output{}, errors.New("its end is not known")
	}
	out := Output{Text: strings.ToValidUTF8(string(b[:i]), "?"), Code: trimmed(b[i:])}
	if i > maxOutput {
		out.Text, out.Cut = strings.ToValidUTF8(string(b[:maxOutput]), "?"), true
	}
	if out.Code == "" {
		return Output{}, errors.New("its end is not known")
	}
	return out, nil
}

func (h Container) Answer(ctx context.Context, chat, id, text string) error {
	_, err := h.ready(h.sh(ctx, io.Reader(strings.NewReader(text)), answerScript, chat, id))
	return err
}
