package desk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/clipperhouse/displaywidth"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tmuxkeys"
)

// ErrNotAsked is an answer to a question that is not, or no longer, open.
var ErrNotAsked = errors.New("this question is not open any more")

const (
	askTail   = 1 << 20                        // of a transcript's end, where an open question is
	askText   = fleetapi.ChatAnswerText + 1024 // bytes of one's own words, with who says them
	askSteps  = 200                            // keys for one dialog, at most
	askLooks  = 40                             // looks at the screen after a key, askEvery apart
	askEvery  = 50 * time.Millisecond
	askAct    = time.Minute
	askUndo   = 15 * time.Second // to take a failed answer back out of its dialog
	askResult = 10 * time.Second // for the answer to be in the transcript
	askOther  = "Type something else"
)

// readTailScript prints the last $2 bytes of a transcript of the user's; 3 is none there.
const readTailScript = `l=$2; set -- "$HOME"/.claude/projects/*/"$1".jsonl; [ -f "$1" ] || exit 3; tail -c "$l" "$1"`

func (m *Manager) transcriptTail(ctx context.Context, user, id string, limit int) ([]byte, error) {
	none := fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
	if !sessionID.MatchString(id) {
		return nil, invalidf("transcript %q", id)
	}
	if user != "" {
		out, err := m.runAsUpTo(ctx, limit, user, nil, readTailScript, id, strconv.Itoa(limit))
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 3 {
			return nil, none
		}
		return out, err
	}
	path := m.transcriptPath(id)
	if path == "" {
		return nil, none
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, none
	}
	return io.ReadAll(io.NewSectionReader(f, max(0, fi.Size()-int64(limit)), int64(limit)))
}

// askLine is a line of a transcript, as far as questions go.
type askLine struct {
	Type    string `json:"type"`
	Side    bool   `json:"isSidechain"`
	Meta    bool   `json:"isMeta"`
	Message *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Result json.RawMessage `json:"toolUseResult"`
}

type askBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
}

// asked is what a transcript's end says of questions: the open one, nil when
// there is none, and of those that are over, by id, each question's answer
// (nil for a dialog that was cancelled).
func asked(b []byte) (open *fleetapi.ChatQuestion, over map[string]map[string]string) {
	over = map[string]map[string]string{}
	var pending []fleetapi.ChatQuestion
	for line := range bytes.Lines(b) {
		var l askLine
		if json.Unmarshal(line, &l) != nil || l.Side || l.Meta || l.Message == nil {
			continue
		}
		var blocks []askBlock
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			if l.Type == "user" { // a new prompt: what was asked before is over
				pending = nil
			}
			continue
		}
		results := false
		for _, bl := range blocks {
			switch {
			case l.Type == "assistant" && bl.Type == "tool_use" && bl.Name == "AskUserQuestion":
				if q, ok := questionOf(bl); ok {
					pending = append(pending, q)
				}
			case l.Type == "user" && bl.Type == "tool_result":
				results = true
				pending = slices.DeleteFunc(pending, func(q fleetapi.ChatQuestion) bool { return q.ID == bl.ToolUseID })
				var r struct {
					Answers map[string]string `json:"answers"`
				}
				_ = json.Unmarshal(l.Result, &r) // a cancelled one's is a string
				over[bl.ToolUseID] = r.Answers
			}
		}
		if l.Type == "user" && !results {
			pending = nil
		}
	}
	if len(pending) > 0 {
		open = &pending[0]
	}
	return open, over
}

func questionOf(bl askBlock) (q fleetapi.ChatQuestion, ok bool) {
	var in struct {
		Questions []struct {
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(bl.Input, &in) != nil || len(in.Questions) == 0 || bl.ID == "" {
		return q, false
	}
	q.ID = bl.ID
	for _, x := range in.Questions {
		p := fleetapi.ChatQuestionPart{Header: x.Header, Text: x.Question, Multi: x.MultiSelect, Options: []fleetapi.ChatOption{}}
		for _, o := range x.Options {
			p.Options = append(p.Options, fleetapi.ChatOption{Label: o.Label, About: o.Description})
		}
		q.Questions = append(q.Questions, p)
	}
	return q, true
}

// Question is the question Claude Code session id of an OS user ("" is
// fleetd's own) last asked and has no answer to, nil when there is none. Only
// a session that waits has its dialog up: one that was killed has none.
func (m *Manager) Question(ctx context.Context, user, id string) (*fleetapi.ChatQuestion, error) {
	b, err := m.transcriptTail(ctx, user, id, askTail)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	q, _ := asked(b)
	return q, nil
}

// checkAnswers is the answers as they are typed (on one line each), or why they fit q's questions not.
func checkAnswers(q fleetapi.ChatQuestion, in []fleetapi.ChatAnswerPart) ([]fleetapi.ChatAnswerPart, error) {
	if len(in) != len(q.Questions) {
		return nil, invalidf("%d answers to %d questions: want one each, in their order", len(in), len(q.Questions))
	}
	out := slices.Clone(in)
	for i, a := range out {
		p := q.Questions[i]
		for n, c := range a.Choices {
			if !slices.ContainsFunc(p.Options, func(o fleetapi.ChatOption) bool { return o.Label == c }) {
				return nil, invalidf("question %d has no option %q", i+1, c)
			}
			if slices.Contains(a.Choices[:n], c) {
				return nil, invalidf("question %d: option %q twice", i+1, c)
			}
		}
		if len(a.Text) > askText {
			return nil, invalidf("question %d: text of %d bytes, the most is %d", i+1, len(a.Text), askText)
		}
		// A line break would let words begin a line of the dialog, as its options do.
		text := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ", "\u2028", " ", "\u2029", " ").Replace(strings.ToValidUTF8(a.Text, ""))
		a.Text = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, text))
		if squeeze(a.Text) == squeeze(askOther) {
			return nil, invalidf("question %d: the text is the dialog's own %q", i+1, askOther)
		}
		n := len(a.Choices)
		if a.Text != "" {
			n++
		}
		switch {
		case n == 0:
			return nil, invalidf("question %d has no answer", i+1)
		case n > 1 && !p.Multi:
			return nil, invalidf("question %d takes one option, or text", i+1)
		}
		out[i] = a
	}
	return out, nil
}

// wanted is an answer as Claude Code writes it down: the options in their order, then the words.
func wanted(p fleetapi.ChatQuestionPart, a fleetapi.ChatAnswerPart) string {
	var l []string
	for _, o := range p.Options {
		if slices.Contains(a.Choices, o.Label) {
			l = append(l, o.Label)
		}
	}
	if a.Text != "" {
		l = append(l, a.Text)
	}
	return strings.Join(l, ", ")
}

// Answer answers the question id that session name's Claude Code asks, by the
// keys of its dialog. Each key is pressed only while that very dialog is on
// the screen, and the outcome is read in the transcript. may, when given, is
// asked right before the first key. ErrNotAsked is a question that is over,
// ErrNotTaking a screen that does not show it.
func (m *Manager) Answer(ctx context.Context, name, id string, in []fleetapi.ChatAnswerPart, may func() error) error {
	leave, err := m.saying.enter(ctx, name)
	if err != nil {
		return err
	}
	defer leave()
	r, err := m.asks(ctx, name)
	if err != nil {
		return err
	}
	q, err := m.Question(ctx, r.User, r.Claude)
	if err != nil {
		return err
	}
	if q == nil || q.ID != id {
		return ErrNotAsked
	}
	answers, err := checkAnswers(*q, in)
	if err != nil {
		return err
	}
	if err := m.askFits(ctx, name, *q, answers); err != nil {
		return err
	}
	if may != nil {
		if err := may(); err != nil {
			return err
		}
	}
	// One act, as in Say: half an answer would stand in the dialog.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), askAct)
	defer cancel()
	d := &dialog{q: *q, answers: answers, was: map[int]askView{}}
	if err := m.askType(ctx, name, d.next); err != nil {
		if len(d.was) > 0 { // what it did so far is taken back, as long as the dialog is there and only holds that
			back, cancel := context.WithTimeout(context.WithoutCancel(ctx), askUndo)
			defer cancel()
			if err := m.askType(back, name, d.back); err != nil {
				m.logf("%s: a failed answer stands half in its dialog: %v", name, err)
			}
		}
		return err
	}
	m.touch()
	for deadline := time.Now().Add(askResult); ; {
		b, err := m.transcriptTail(ctx, r.User, r.Claude, askTail)
		if err != nil {
			return err
		}
		if _, over := asked(b); over != nil {
			if got, ok := over[id]; ok {
				for i, p := range q.Questions {
					if squeeze(got[p.Text]) != squeeze(wanted(p, answers[i])) {
						return fmt.Errorf("%w: it was answered otherwise, at its terminal", ErrNotAsked)
					}
				}
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%w: the answer was typed, and its transcript does not show it", ErrNotTaking)
		}
		if err := pause(ctx, 4*askEvery); err != nil {
			return err
		}
	}
}

// askType presses the keys that next gives for the screen, until the last.
func (m *Manager) askType(ctx context.Context, name string, next func(from string) (askKey, error)) error {
	for range askSteps {
		screen, err := m.screen(ctx, name)
		if err != nil {
			return err
		}
		from := fromRule(screen)
		k, err := next(from)
		if err != nil {
			return err
		}
		if k.key != "" || k.paste != "" {
			if err := m.askPress(ctx, name, from, k); err != nil {
				return err
			}
		}
		if k.last {
			return nil
		}
		if err := m.askMoved(ctx, name, from); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: its dialog does not come to an end", ErrNotTaking)
}

// askFits says whether q's dialog, with the answers in it, can be told apart
// and is whole on session name's screen: Claude Code scrolls a taller one.
func (m *Manager) askFits(ctx context.Context, name string, q fleetapi.ChatQuestion, answers []fleetapi.ChatAnswerPart) error {
	for i, p := range q.Questions {
		if slices.ContainsFunc(q.Questions[:i], func(o fleetapi.ChatQuestionPart) bool { return loose(o.Text) == loose(p.Text) }) {
			return fmt.Errorf("%w: two of its questions read alike, to be answered at its terminal", ErrNotTaking)
		}
	}
	out, err := m.tmux(ctx, "display-message", "-p", "-t", "="+name+":", "#{pane_width} #{pane_height}")
	if err != nil {
		return fmt.Errorf("tmux: %w", err)
	}
	var w, h int
	if _, err := fmt.Sscan(string(out), &w, &h); err != nil {
		return fmt.Errorf("tmux: a window of %q: %w", out, err)
	}
	if need := askHeight(q, answers, w); need >= h {
		return fmt.Errorf("%w: its dialog with this answer takes %d lines, and its window has %d: answer in fewer words, or make it larger", ErrNotTaking, need, h)
	}
	return nil
}

// askHeight is how many lines the tallest page of a dialog takes in a window w wide, about, and rather too many.
func askHeight(q fleetapi.ChatQuestion, answers []fleetapi.ChatAnswerPart, w int) (most int) {
	const around = 7 // the rule, the tabs, the last line, and blank ones
	review := around + 2
	for i, p := range q.Questions {
		n := around + wrapped(p.Text, w-6) + wrapped(cmp.Or(answers[i].Text, askOther), w-13)
		for _, o := range p.Options {
			n += wrapped(o.Label, w-13)
			if o.About != "" {
				n += wrapped(o.About, w-13)
			}
		}
		most = max(most, n)
		review += wrapped(wanted(p, answers[i]), w-displaywidth.String(p.Header)-20)
	}
	if len(q.Questions) > 1 {
		most = max(most, review)
	}
	return most
}

// wrapped is how many lines of w columns text takes, broken between words; a longer word is broken anywhere.
func wrapped(text string, w int) int {
	w = max(w, 10)
	n := 0
	for line := range strings.Lines(text) {
		n++
		at := 0
		for _, f := range strings.Fields(line) {
			l := displaywidth.String(f)
			switch {
			case at == 0:
			case at+1+l <= w:
				at += 1 + l
				continue
			default:
				n++
			}
			for ; l > w; l -= w - 1 { // a wide character may not fit the last column
				n++
			}
			at = l
		}
	}
	return max(n, 1)
}

// asks is session name's record when its Claude Code has the terminal and waits for an answer.
func (m *Manager) asks(ctx context.Context, name string) (record, error) {
	m.readFiles(ctx, name)
	m.mu.Lock()
	defer m.mu.Unlock()
	live, err := m.sync(ctx)
	if err != nil {
		return record{}, err
	}
	i := m.find(name)
	if i < 0 {
		return record{}, fmt.Errorf("%w %q", ErrNoSession, name)
	}
	if p, up := live[name]; !up || !p.claude || p.shown != "claude" || !p.asked {
		return record{}, ErrNotAsked
	}
	return m.st.Sessions[i], nil
}

// askMoved waits until the screen is another than from.
func (m *Manager) askMoved(ctx context.Context, name, from string) error {
	for range askLooks {
		if err := pause(ctx, askEvery); err != nil {
			return err
		}
		screen, err := m.screen(ctx, name)
		if err != nil {
			return err
		}
		if fromRule(screen) != from {
			return nil
		}
	}
	return fmt.Errorf("%w: its dialog does not take the keys", ErrNotTaking)
}

// askScript presses key $2 in pane $1, or pastes tmux buffer $3 there, only if
// its screen still ends in what is on stdin; else it prints "moved". From $4 on it is tmux.
const askScript = tmuxkeys.Sh + `want=$(cat); pane=$1; key=$2; buf=$3; shift 3
now=$("$@" capture-pane -p -t "$pane") || exit 1
case "$now" in "$want"|*"
$want") ;; *) echo moved; exit 0 ;; esac
[ "$("$@" display-message -p -t "$pane" '#{pane_in_mode}')" = 0 ] || keys "$@" send-keys -t "$pane" -X cancel
if [ -n "$buf" ]; then exec "$@" paste-buffer -d -p -r -b "$buf" -t "$pane"; fi
keys "$@" send-keys -t "$pane" "$key"`

func (m *Manager) askPress(ctx context.Context, name, from string, k askKey) error {
	buf := ""
	if k.paste != "" {
		buf = "ask-" + randHex(6)
		if err := m.loadBuffer(ctx, buf, k.paste); err != nil {
			return err
		}
	}
	out, err := m.runIn(ctx, from, append([]string{"/bin/sh", "-c", askScript, "sh", "=" + name + ":", k.key, buf, m.Tmux}, m.tmuxArgs()...))
	if err == nil && strings.TrimSpace(string(out)) != "moved" {
		return nil
	}
	if buf != "" {
		_, _ = m.tmux(context.WithoutCancel(ctx), "delete-buffer", "-b", buf)
	}
	if err != nil {
		return fmt.Errorf("tmux: %w", err)
	}
	return fmt.Errorf("%w: somebody is at its dialog", ErrNotTaking)
}

// fromRule is a screen from its last rule on: a dialog of Claude Code's is below one.
func fromRule(screen string) string {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "──") {
			return strings.Join(lines[i:], "\n")
		}
	}
	return ""
}

// askView is a dialog as its screen shows it.
type askView struct {
	at     int      // which question; len(questions) is the review before all are sent
	rows   []askRow // the options, then one's own words; in the review: submit, cancel
	cursor int      // the row the cursor is on; len(rows) is Next or Submit below a pick-many list
}

type askRow struct {
	text    string // what is right of its number and box, squeezed
	checked bool
}

var (
	askRowLine = regexp.MustCompile(`^ *(❯)? *(\d+)\. (?:\[([ ✔])\] )?(.*)$`)
	askEndLine = regexp.MustCompile(`^ *(❯)? *(Next|Submit)$`)
)

// squeeze is s without its white space: a screen wraps lines where it likes.
func squeeze(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// loose is s without what a terminal may draw otherwise than it was written:
// white space, marks that join the character before, and invisible ones.
func loose(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.In(r, unicode.Cf, unicode.M) {
			return -1
		}
		return r
	}, s)
}

// readAsk reads q's dialog off a screen that begins at the dialog's rule. Any
// other dialog, or one that the screen does not hold whole, is ErrNotTaking.
func readAsk(from string, q fleetapi.ChatQuestion) (v askView, err error) {
	other := fmt.Errorf("%w: its screen does not show this question's dialog", ErrNotTaking)
	lines := strings.Split(strings.TrimRight(from, "\n "), "\n")
	if len(lines) < 5 || !strings.Contains(lines[len(lines)-1], "↑/↓ to navigate") || !strings.HasSuffix(lines[len(lines)-1], "esc to cancel") {
		return v, other
	}
	tabs := " Ask "
	if len(q.Questions) == 1 {
		tabs += "· " + q.Questions[0].Header
	}
	if !strings.HasPrefix(squeeze(lines[1]), squeeze(tabs)) {
		return v, other
	}
	if len(q.Questions) > 1 {
		rest := squeeze(strings.TrimPrefix(strings.TrimSpace(lines[1]), "Ask"))
		for _, p := range q.Questions {
			var ok bool
			if rest, ok = strings.CutPrefix(rest, squeeze(p.Header)); !ok {
				return v, other
			}
			rest = strings.TrimPrefix(rest, "✔")
		}
		if rest != "Submit" {
			return v, other
		}
	}
	var head strings.Builder
	v.cursor = -1
	boxes, end := 0, false
	// The last row is one's own words, and they may read like anything: no row
	// begins after it, and Next or Submit is the last line only.
	body, most := lines[2:len(lines)-1], 2
	for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
		body = body[:len(body)-1]
	}
	for i, l := range body {
		if g := askEndLine.FindStringSubmatch(l); g != nil && i == len(body)-1 && len(v.rows) == most && boxes == most {
			if end = true; g[1] != "" {
				v.cursor = len(v.rows)
			}
			continue
		}
		if len(v.rows) == 0 {
			if i := slices.IndexFunc(q.Questions, func(p fleetapi.ChatQuestionPart) bool { return loose(p.Text) == loose(head.String()) }); i >= 0 {
				most = len(q.Questions[i].Options) + 1
			}
		}
		if g := askRowLine.FindStringSubmatch(l); g != nil && len(v.rows) < most && g[2] == strconv.Itoa(len(v.rows)+1) {
			if g[1] != "" {
				v.cursor = len(v.rows)
			}
			if g[3] != "" {
				boxes++
			}
			v.rows = append(v.rows, askRow{text: squeeze(g[4]), checked: g[3] == "✔"})
			continue
		}
		switch {
		case len(v.rows) == 0:
			head.WriteString(squeeze(strings.TrimPrefix(strings.TrimSpace(l), "│")))
		default:
			v.rows[len(v.rows)-1].text += squeeze(l)
		}
	}
	if v.cursor < 0 {
		return v, other
	}
	v.at = slices.IndexFunc(q.Questions, func(p fleetapi.ChatQuestionPart) bool {
		if loose(head.String()) != loose(p.Text) || len(v.rows) != len(p.Options)+1 || p.Multi != end || p.Multi != (boxes == len(v.rows)) || !p.Multi && boxes > 0 {
			return false
		}
		for i, o := range p.Options {
			if loose(v.rows[i].text) != loose(o.Label+o.About) {
				return false
			}
		}
		return true
	})
	if v.at >= 0 {
		return v, nil
	}
	if len(q.Questions) > 1 && !end && boxes == 0 && len(v.rows) == 2 && v.rows[0].text == "Submitanswers" && v.rows[1].text == "Cancel" {
		v.at = len(q.Questions)
		return v, nil
	}
	return v, other
}

// askKey is the next key for a dialog, or the words to paste; last is the one that sends the answers.
type askKey struct {
	key, paste string
	last       bool
}

// dialog is an answer on its way: the questions before at are answered.
type dialog struct {
	q       fleetapi.ChatQuestion
	answers []fleetapi.ChatAnswerPart
	at      int
	typed   bool            // the words for question at were pasted
	garbled bool            // the last ones do not read as they were pasted
	was     map[int]askView // each question as it was before, until it is that again (back)
}

// next is the key that brings the dialog on the screen nearer to the answers.
func (d *dialog) next(from string) (askKey, error) {
	v, err := readAsk(from, d.q)
	if err != nil {
		return askKey{}, err
	}
	n := len(d.q.Questions)
	to := func(row int) askKey {
		if v.cursor < row {
			return askKey{key: "Down"}
		}
		return askKey{key: "Up"}
	}
	if v.at != d.at { // somebody turned the pages, or it opened on another
		if v.at < n && v.cursor >= len(d.q.Questions[v.at].Options) {
			return askKey{key: "Up"}, nil // in one's own words the arrows move in the text
		}
		if v.at > d.at {
			return askKey{key: "Left"}, nil
		}
		return askKey{key: "Right"}, nil
	}
	if v.at == n { // the review names every answer
		if v.cursor != 0 {
			return to(0), nil
		}
		var all strings.Builder
		for i, p := range d.q.Questions {
			all.WriteString(loose(p.Header + ":" + wanted(p, d.answers[i])))
		}
		if !strings.HasPrefix(loose(afterTabs(from)), all.String()+"❯1.") {
			return askKey{}, fmt.Errorf("%w: its dialog holds other answers", ErrNotTaking)
		}
		return askKey{key: "Enter", last: true}, nil
	}
	if _, ok := d.was[v.at]; !ok {
		d.was[v.at] = v
	}
	p, a := d.q.Questions[v.at], d.answers[v.at]
	own := len(p.Options)
	done := func() askKey {
		d.at, d.typed = d.at+1, false
		return askKey{key: "Enter", last: n == 1}
	}
	if p.Multi {
		for i, o := range p.Options {
			if v.rows[i].checked != slices.Contains(a.Choices, o.Label) {
				if v.cursor != i {
					return to(i), nil
				}
				return askKey{key: "Space"}, nil
			}
		}
	} else if a.Text == "" {
		i := slices.IndexFunc(p.Options, func(o fleetapi.ChatOption) bool { return o.Label == a.Choices[0] })
		if v.cursor != i {
			return to(i), nil
		}
		return done(), nil
	}
	row := v.rows[own]
	empty := row.text == squeeze(askOther)
	switch {
	case a.Text == "" && empty && !row.checked:
	case a.Text != "" && d.typed && loose(row.text) == loose(a.Text):
	case v.cursor != own:
		return to(own), nil
	case !empty:
		if d.typed {
			d.garbled = true
			return askKey{}, fmt.Errorf("%w: its dialog does not show the words as they were typed", ErrNotTaking)
		}
		return askKey{key: "C-u"}, nil
	case a.Text == "":
		return askKey{}, fmt.Errorf("%w: its dialog has one's own words ticked, and none there", ErrNotTaking)
	default:
		d.typed = true
		return askKey{paste: a.Text}, nil
	}
	if p.Multi && v.cursor != own+1 {
		return to(own + 1), nil
	}
	return done(), nil
}

// back is the key that brings the dialog nearer to what it was before the
// answer: the boxes ticked as they were, and none of its words. An option
// chosen on an earlier page stays marked: Claude Code has no key against that,
// and nothing is sent. Words that are not the answer's are left alone.
func (d *dialog) back(from string) (askKey, error) {
	v, err := readAsk(from, d.q)
	if err != nil {
		return askKey{}, err
	}
	to := -1
	for i := range d.was {
		to = max(to, i)
	}
	if to < 0 {
		return askKey{last: true}, nil
	}
	if v.at != to {
		if v.at < len(d.q.Questions) && v.cursor >= len(d.q.Questions[v.at].Options) {
			return askKey{key: "Up"}, nil
		}
		if v.at > to {
			return askKey{key: "Left"}, nil
		}
		return askKey{key: "Right"}, nil
	}
	own := len(d.q.Questions[to].Options)
	move := func(row int, key string) (askKey, error) {
		switch {
		case v.cursor < row:
			key = "Down"
		case v.cursor > row:
			key = "Up"
		}
		return askKey{key: key}, nil
	}
	for i, r := range d.was[to].rows[:own] {
		if v.rows[i].checked != r.checked {
			return move(i, "Space")
		}
	}
	text, words := loose(v.rows[own].text), loose(d.answers[to].Text)
	if text != loose(askOther) && words != "" && (strings.HasPrefix(words, text) || d.garbled && to == d.at) {
		return move(own, "C-u")
	}
	delete(d.was, to)
	return d.back(from)
}

// afterTabs is a dialog below its first line.
func afterTabs(from string) string {
	_, rest, _ := strings.Cut(from, "\n")
	_, rest, _ = strings.Cut(rest, "\n")
	return rest
}
