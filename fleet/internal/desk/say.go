package desk

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/tmuxkeys"
)

// ErrNotTaking is a session that cannot be given a message now: a dialog is
// up, or no Claude Code has its terminal.
var ErrNotTaking = errors.New("the session takes no message now")

// How long Say waits for a session still starting, how often it looks, how
// long Claude Code has to take in a paste, and how often Enter is pressed.
var (
	SayWait   = 60 * time.Second
	sayEvery  = time.Second
	saySettle = 700 * time.Millisecond
)

const sayTries = 4

// sayAct bounds a paste and its Enters.
const sayAct = 60 * time.Second

// sayUndo bounds taking a message that did not go out of the input box again.
const sayUndo = 15 * time.Second

// startingFor is how long after its start a session without a Claude Code may still be starting it.
const startingFor = 2 * time.Minute

// leaves are the words Claude Code takes, alone, as its /exit.
var leaves = []string{"exit", "quit", "logout"}

// plainMessage is text as it may be pasted into Claude Code: no control
// character (a key, an escape), and never first what it reads as more than
// words: / a command, ! a shell line, # @ & and the like, or a bare "exit".
// The space at the end keeps a last \ from turning Enter into a new line, and
// a last word from being completed. "" when nothing is left.
func plainMessage(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "    ").Replace(strings.ToValidUTF8(text, ""))
	text = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, text))
	if text == "" {
		return ""
	}
	first := []rune(text)[0]
	if !unicode.IsLetter(first) && !unicode.IsDigit(first) || slices.Contains(leaves, strings.ToLower(text)) {
		text = "Message: " + text
	}
	return text + " "
}

// sayLocks lets one message at a time into each session.
type sayLocks struct {
	mu sync.Mutex
	m  map[string]chan struct{}
}

func (l *sayLocks) enter(ctx context.Context, name string) (leave func(), err error) {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]chan struct{}{}
	}
	c := l.m[name]
	if c == nil {
		c = make(chan struct{}, 1)
		l.m[name] = c
	}
	l.mu.Unlock()
	select {
	case c <- struct{}{}:
		return func() { <-c }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Say gives the Claude Code in session name a message as a person at its
// keyboard would, as plain words (plainMessage). It is one paste from a tmux
// buffer (send-keys takes no more than 16 KB), then Enter, each only while
// Claude Code's input box is on the screen, empty, and no dialog is: what
// somebody is typing there would be sent with it (ErrNotTaking). A session still
// starting is waited for, up to SayWait. may, when given, is asked right
// before the paste whether the message may still be said; one that is pasted
// is sent, whatever becomes of its sender.
func (m *Manager) Say(ctx context.Context, name, text string, may func() error) (err error) {
	if text = plainMessage(text); text == "" {
		return invalidf("an empty message")
	}
	leave, err := m.saying.enter(ctx, name)
	if err != nil {
		return err
	}
	defer leave()
	for deadline := time.Now().Add(SayWait); ; {
		starting, err := m.takes(ctx, name)
		if err == nil {
			break
		}
		if !starting || !time.Now().Before(deadline) {
			return err
		}
		if err := pause(ctx, sayEvery); err != nil {
			return err
		}
	}
	if may != nil {
		if err := may(); err != nil {
			return err
		}
	}
	// From here to its Enter it is one act: half of one would go with the next person's message.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sayAct)
	defer cancel()
	drop, unsend := m.saidBy(ctx, name, text), m.sends(text)
	pasted := false
	defer func() {
		if err != nil {
			if pasted { // left there, the words would keep everybody else's out
				_ = pause(context.WithoutCancel(ctx), saySettle) // it may not show yet
				m.unsay(ctx, name, func(box string) bool { return isWhole(box, text) })
			}
			drop()
			unsend()
		}
	}()
	mark := markOf(loose(text))
	box, _, err := m.inputBox(ctx, name)
	if err != nil {
		return err
	}
	// A dialog may have come between an earlier try's paste and its Enter: the text is still there.
	typed, _ := m.tmux(ctx, "show-options", "-pqv", "-t", "="+name+":", "@fleet_typed")
	if strings.TrimSpace(string(typed)) != mark || !isOf(box, text) {
		if box != "" && (m.writers(ctx, name) || !m.unsay(ctx, name, func(box string) bool { return isLeft(box, strings.TrimSpace(string(typed))) })) {
			return errTyping
		}
		if _, err := m.tmux(ctx, "set-option", "-p", "-t", "="+name+":", "@fleet_typed", mark); err != nil {
			return fmt.Errorf("tmux: %w", err)
		}
		buf := "say-" + randHex(6)
		if err := m.loadBuffer(ctx, buf, text); err != nil {
			return err
		}
		pasted = true
		if err := m.press(ctx, name, buf, text); err != nil {
			_, _ = m.tmux(context.WithoutCancel(ctx), "delete-buffer", "-b", buf)
			return err
		}
	}
	pasted = true
	for try := 1; ; try++ {
		if err := pause(ctx, saySettle); err != nil {
			return err
		}
		if try > 1 {
			if box, _, err := m.inputBox(ctx, name); err != nil || !holdsText(box, text) {
				break // sent: its turn may ask something already
			}
			if try > sayTries {
				return fmt.Errorf("%w: the text stands in its input box, not sent", ErrNotTaking)
			}
		}
		if err := m.press(ctx, name, "", text); err != nil {
			return err
		}
	}
	_, _ = m.tmux(ctx, "set-option", "-p", "-u", "-t", "="+name+":", "@fleet_typed")
	m.touch()
	return nil
}

// unsay takes words of fleetd's that were not sent out of session name's input
// box, only while own says that the box holds those and nothing else.
func (m *Manager) unsay(ctx context.Context, name string, own func(box string) bool) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sayUndo)
	defer cancel()
	was, last := "", ""
	for look := 0; ; look++ {
		box, from, err := m.inputBox(ctx, name)
		switch {
		case err != nil:
			m.logf("%s: words that were not sent stand in its input box: %v", name, err)
			return false
		case box == "":
			if was != "" {
				_, _ = m.tmux(ctx, "set-option", "-p", "-u", "-t", "="+name+":", "@fleet_typed")
			}
			return true
		case was == "" && !own(box), was != "" && !strings.HasPrefix(was, loose(box)):
			return false // somebody's own words are there
		}
		was = loose(box)
		if from != last || look%20 == 0 { // a line of the box at a time, the next once it shows
			if m.askPress(ctx, name, from, askKey{key: "C-u"}) == nil {
				last = from
			}
		}
		if pause(ctx, askEvery) != nil {
			return false
		}
	}
}

// writers says whether somebody may be typing in session name: a client that does not only watch.
func (m *Manager) writers(ctx context.Context, name string) bool {
	out, err := m.tmux(ctx, "list-clients", "-t", "="+name, "-F", "#{client_readonly}")
	return err != nil || strings.Contains(string(out), "0")
}

// markOf is how a pane remembers what was pasted there, until it is sent.
func markOf(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// isWhole says an input box holds all of text and nothing else: the words, or the placeholder of a paste as long.
func isWhole(box, text string) bool {
	if n := strings.Count(strings.TrimSpace(text), "\n"); pasteAlone.MatchString(loose(box)) {
		return n == 0 && !strings.Contains(box, "+") || strings.Contains(box, fmt.Sprintf(" +%d lines", n))
	}
	return loose(box) == loose(text)
}

// isLeft says an input box holds just the words of mark. Before, a mark was of
// the text with its spaces, of which a box does not show where a line was only
// wrapped: each way to read it is tried. A paste's placeholder may be anybody's.
func isLeft(box, mark string) bool {
	if mark == "" || markOf(loose(box)) == mark {
		return mark != ""
	}
	lines := strings.Split(box, "\n")
	if len(lines) > 10 {
		return false
	}
	var try func(text string, rest []string) bool
	try = func(text string, rest []string) bool {
		if len(rest) == 0 {
			return markOf(text+" ") == mark
		}
		l := strings.TrimSpace(rest[0])
		return try(text+" "+l, rest[1:]) || try(text+"\n"+l, rest[1:]) || try(text+l, rest[1:])
	}
	return try(strings.TrimSpace(lines[0]), lines[1:])
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}

// takes says why session name takes no message now, nil when it does, and
// whether that is because it is still starting.
func (m *Manager) takes(ctx context.Context, name string) (starting bool, err error) {
	m.readFiles(ctx, name)
	m.mu.Lock()
	live, err := m.sync(ctx)
	var r record
	i := m.find(name)
	if i >= 0 {
		r = m.st.Sessions[i]
	}
	m.mu.Unlock()
	if err != nil {
		return false, err
	}
	p, up := live[name]
	switch {
	case i < 0:
		return false, fmt.Errorf("%w %q", ErrNoSession, name)
	case !up:
		return false, fmt.Errorf("%w: it is not running", ErrNotTaking)
	}
	began := r.Created
	if r.Restored.After(began) {
		began = r.Restored
	}
	starting = m.Now().Sub(began) < startingFor
	// Its session file and the terminal's foreground both: after Claude Code there is a shell, which must never get a word.
	if !p.claude || p.shown != "claude" {
		return starting, fmt.Errorf("%w: no Claude Code has its terminal", ErrNotTaking)
	}
	if p.asked {
		return false, fmt.Errorf("%w: it asks something, to be answered at its terminal", ErrNotTaking)
	}
	_, _, err = m.inputBox(ctx, name)
	return starting && errors.Is(err, ErrNotTaking), err
}

var errTyping = fmt.Errorf("%w: somebody is typing there", ErrNotTaking)

// inputBox is what was typed into the input box on session name's screen, ""
// when nothing was, and the screen from the box on; an error when a dialog or
// no box is there, or when it holds a command or a shell line being typed.
// What Claude Code suggests stands there dim, and is nobody's text.
func (m *Manager) inputBox(ctx context.Context, name string) (box, from string, err error) {
	out, err := m.tmux(ctx, "capture-pane", "-e", "-p", "-t", "="+name+":")
	if err != nil {
		return "", "", fmt.Errorf("capture: %w", err)
	}
	screen, dim := undim(string(out))
	box, from, err = readBox(screen)
	if err != nil || box == "" {
		return "", from, err
	}
	lines := dim[len(dim)-strings.Count(from, "\n")-1:]
	suggested := false
	for i, l := range lines[1:] {
		if strings.HasPrefix(strings.TrimSpace(strings.Split(from, "\n")[i+1]), "──") {
			break
		}
		if l.typed {
			return box, from, nil
		}
		suggested = suggested || l.dim
	}
	if suggested {
		box = ""
	}
	return box, from, nil
}

// dimLine is how a line of a screen is drawn: with dim words, and with words
// that are neither dim nor under the cursor nor the prompt.
type dimLine struct{ dim, typed bool }

// undim is a screen captured with its styles (capture-pane -e) as one without
// them reads, and how each of its lines is drawn. The cursor is one reversed
// character: on a suggestion it is on its first, which is then not dim.
func undim(styled string) (screen string, lines []dimLine) {
	var b, line strings.Builder
	var l dimLine
	dim, reversed := false, false
	end := func() {
		b.WriteString(strings.TrimRight(line.String(), " "))
		line.Reset()
		lines, l = append(lines, l), dimLine{}
	}
	for i := 0; i < len(styled); {
		if styled[i] == 0x1b && i+1 < len(styled) {
			if styled[i+1] == ']' { // a link, to its end
				rest := styled[i:]
				n := len(rest)
				if e := strings.Index(rest, "\x1b\\"); e >= 0 {
					n = e + 2
				}
				if e := strings.IndexByte(rest, 7); e >= 0 && e < n {
					n = e + 1
				}
				i += n
				continue
			}
			g := sgr.FindStringSubmatch(styled[i:])
			if g == nil {
				i += 2
				continue
			}
			i += len(g[0])
			p := strings.Split(g[1], ";")
			for k := 0; k < len(p); k++ {
				switch p[k] {
				case "", "0":
					dim, reversed = false, false
				case "2":
					dim = true
				case "22":
					dim = false
				case "7":
					reversed = true
				case "27":
					reversed = false
				case "38", "48", "58": // a colour: 5;n or 2;r;g;b
					if k+1 < len(p) && p[k+1] == "5" {
						k += 2
					} else {
						k += 4
					}
				}
			}
			continue
		}
		r, n := utf8.DecodeRuneInString(styled[i:])
		i += n
		if r == '\n' {
			end()
			b.WriteByte('\n')
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if !unicode.IsSpace(r) && !(r == '❯' && strings.TrimSpace(line.String()) == "") {
			l.dim = l.dim || dim
			l.typed = l.typed || !dim && !reversed
		}
		line.WriteRune(r)
	}
	end()
	screen = strings.TrimRight(b.String(), "\n")
	return screen, lines[:strings.Count(screen, "\n")+1]
}

var sgr = regexp.MustCompile(`^\x1b\[([0-9;]*)m`)

// aPaste is how the input box shows a long paste.
var aPaste = regexp.MustCompile(`\[Pasted text #\d+(?: \+\d+ lines)?\]`)

// isOf says an input box holds text, or a part of it, and nothing else.
func isOf(box, text string) bool {
	box = loose(box)
	return box != "" && (strings.Contains(loose(text), box) || pasteAlone.MatchString(box))
}

var pasteAlone = regexp.MustCompile(`^\[Pastedtext#\d+(?:\+\d+lines)?\]$`)

// besides says an input box holds text and something beside it.
func besides(box, text string) bool {
	if isOf(box, text) {
		return false
	}
	return strings.Contains(loose(box), loose(text)) || aPaste.MatchString(box)
}

func (m *Manager) screen(ctx context.Context, name string) (string, error) {
	out, err := m.tmux(ctx, "capture-pane", "-p", "-t", "="+name+":")
	if err != nil {
		return "", fmt.Errorf("capture: %w", err)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// readBox is the input box of a Claude Code screen (between its last two
// rules, after its ❯), and the screen from the box on.
func readBox(screen string) (box, from string, err error) {
	if d := reconcile.Blocking(screen); d != "" {
		return "", "", fmt.Errorf("%w: it shows %s, to be answered at its terminal", ErrNotTaking, d)
	}
	lines := strings.Split(screen, "\n")
	top, bottom := -1, -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "──") {
			top, bottom = bottom, i
		}
	}
	if top < 0 || top+1 >= bottom {
		return "", "", fmt.Errorf("%w: its input box is not on its screen", ErrNotTaking)
	}
	box, ok := strings.CutPrefix(strings.TrimSpace(strings.Join(lines[top+1:bottom], "\n")), "❯")
	if !ok {
		return "", "", fmt.Errorf("%w: its input box is not at its prompt", ErrNotTaking)
	}
	if box = strings.TrimSpace(box); strings.HasPrefix(box, "/") || strings.HasPrefix(box, "!") {
		return "", "", fmt.Errorf("%w: a command is being typed at its terminal", ErrNotTaking)
	}
	return box, strings.Join(lines[top:], "\n"), nil
}

// holdsText says an input box holds text: its start, or a paste's placeholder.
func holdsText(box, text string) bool {
	first, _, _ := strings.Cut(text, "\n")
	if r := []rune(first); len(r) > 30 {
		first = string(r[:30])
	}
	return strings.Contains(box, "[Pasted text") || strings.Contains(box, strings.TrimSpace(first))
}

// loadBuffer puts text in tmux buffer buf, from stdin: it is in no command line.
func (m *Manager) loadBuffer(ctx context.Context, buf, text string) error {
	ctx, cancel := context.WithTimeout(ctx, tmuxTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.Tmux, m.tmuxArgs("load-buffer", "-b", buf, "-")...)
	cmd.Env, cmd.Dir, cmd.Stdin, cmd.WaitDelay = m.env(), m.Home, strings.NewReader(text), time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("tmux load-buffer: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// pressScript pastes tmux buffer $2 into pane $1, or with no buffer presses
// Enter there, only if its screen still ends in what is on stdin; else it
// prints "moved". From $3 on it is tmux itself. A pane someone scrolled back is brought out of that first.
const pressScript = tmuxkeys.Sh + `want=$(cat); pane=$1; buf=$2; shift 2
now=$("$@" capture-pane -p -t "$pane") || exit 1
case "$now" in "$want"|*"
$want") ;; *) echo moved; exit 0 ;; esac
[ "$("$@" display-message -p -t "$pane" '#{pane_in_mode}')" = 0 ] || keys "$@" send-keys -t "$pane" -X cancel
if [ -n "$buf" ]; then exec "$@" paste-buffer -d -p -r -b "$buf" -t "$pane"; fi
keys "$@" send-keys -t "$pane" Enter`

const pressTries = 5

// press pastes buffer buf, which holds text, into session name, or with ""
// presses Enter, looking at the screen in the very command that does it: a
// dialog gets nothing, nor does a box where somebody typed something else.
func (m *Manager) press(ctx context.Context, name, buf, text string) error {
	for range pressTries {
		box, from, err := m.inputBox(ctx, name)
		if err != nil {
			return err
		}
		if buf != "" && box != "" || buf == "" && besides(box, text) {
			return errTyping
		}
		out, err := m.runIn(ctx, from, append([]string{"/bin/sh", "-c", pressScript, "sh", "=" + name + ":", buf, m.Tmux}, m.tmuxArgs()...))
		if err != nil {
			return fmt.Errorf("tmux: %w", err)
		}
		if strings.TrimSpace(string(out)) != "moved" {
			return nil
		}
	}
	return fmt.Errorf("%w: its screen keeps changing", ErrNotTaking)
}

// readTranscriptScript prints $3 bytes of a transcript of the user's from byte $2 (1 is the first); 3 is none there.
const readTranscriptScript = `n=$2; l=$3; set -- "$HOME"/.claude/projects/*/"$1".jsonl; [ -f "$1" ] || exit 3; tail -c +"$n" "$1" | head -c "$l"`

// TranscriptFrom is at most limit bytes of a Claude Code session's transcript
// from byte from on, as Transcript finds it; os.ErrNotExist when there is none yet.
func (m *Manager) TranscriptFrom(ctx context.Context, user, id string, from int64, limit int) ([]byte, error) {
	if !sessionID.MatchString(id) || from < 0 || limit <= 0 {
		return nil, invalidf("transcript %q from %d", id, from)
	}
	if user != "" {
		out, err := m.runAsUpTo(ctx, limit, user, nil, readTranscriptScript, id, strconv.FormatInt(from+1, 10), strconv.Itoa(limit))
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 3 {
			return nil, fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
		}
		return out, err
	}
	path := m.transcriptPath(id)
	if path == "" {
		return nil, fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
	}
	return io.ReadAll(io.NewSectionReader(f, from, int64(limit)))
}
