package desk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

func ask(id string, parts ...fleetapi.ChatQuestionPart) fleetapi.ChatQuestion {
	return fleetapi.ChatQuestion{ID: id, Questions: parts}
}

func part(header, text string, multi bool, options ...string) fleetapi.ChatQuestionPart {
	p := fleetapi.ChatQuestionPart{Header: header, Text: text, Multi: multi}
	for i := 0; i < len(options); i += 2 {
		p.Options = append(p.Options, fleetapi.ChatOption{Label: options[i], About: options[i+1]})
	}
	return p
}

var (
	colour   = part("Colour", "Which colour do you want?", false, "Red", "warm", "Blue", "cold")
	toppings = part("Toppings", "Which toppings go on it?", true, "Cheese", "soft", "Olives", "salty", "Basil", "green")
	storage  = part("Storage", "Which of the several rather different ways of storing the sessions of the shop should the service use from the next release on, given what we know?", false,
		"Keep the sessions in the database that is there already (Recommended)", "Nothing new to run, but every request then costs a query, and the table has to be cleaned up by a job of its own",
		"Redis", "Fast, one more thing to run")
	few  = part("Toppings", "Which toppings go on it?", true, "Cheese", "soft", "Olives", "salty")
	look = part("Look", "How shall it look?", false, "Boxes", "plain", "Lines", "thin")
)

// The screens are Claude Code 2.1.356's own.
func TestReadAsk(t *testing.T) {
	t.Parallel()
	both := ask("q", colour, toppings)
	for _, k := range []struct {
		file       string
		q          fleetapi.ChatQuestion
		at, cursor int
		checked    []int
	}{
		{"two_first", both, 0, 0, nil},
		{"two_second", both, 1, 0, []int{0}},
		{"two_review", both, 2, 0, nil},
		{"multi_only", ask("q", toppings), 0, 0, nil},
		{"long_80x24", ask("q", storage, few, look), 0, 0, nil},
	} {
		b, err := os.ReadFile(filepath.Join("testdata", "questions", k.file+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		from := fromRule(strings.TrimRight(string(b), "\n"))
		v, err := readAsk(from, k.q)
		if err != nil || v.at != k.at || v.cursor != k.cursor {
			t.Errorf("%s: %+v %v", k.file, v, err)
			continue
		}
		for i, r := range v.rows {
			if r.checked != slices.Contains(k.checked, i) {
				t.Errorf("%s: row %d is %+v", k.file, i, r)
			}
		}
		// Any other question's is not this one's.
		other := ask("q", part("Colour", "Which colour do you want?", false, "Red", "warm", "Green", "cold"), toppings)
		if k.file != "two_second" && k.file != "two_review" {
			if _, err := readAsk(from, other); !errors.Is(err, ErrNotTaking) {
				t.Errorf("%s passes for another question: %v", k.file, err)
			}
		}
	}
	for name, screen := range map[string]string{
		"a permission": rule + "\n  Bash command\n\n  rm -rf build\n\n  Do you want to proceed?\n  ❯ 1. Yes\n    2. No\n\n  ↑/↓ to navigate · enter to select · esc to cancel",
		"an input box": rule + "\n❯ \n" + rule + "\n  ? for shortcuts",
		"nothing":      "",
	} {
		if _, err := readAsk(fromRule(screen), both); !errors.Is(err, ErrNotTaking) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAsked(t *testing.T) {
	t.Parallel()
	use := func(id string) string {
		return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"AskUserQuestion","input":{"questions":[{"question":"Which?","header":"H","multiSelect":true,"options":[{"label":"A","description":"a"}]}]}}]}}` + "\n"
	}
	result := func(id, r string) string {
		return `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `"}]},"toolUseResult":` + r + "}\n"
	}
	for name, k := range map[string]struct{ text, open string }{
		"none":                {`{"type":"user","message":{"content":"hi"}}` + "\n", ""},
		"open":                {`cut off"}` + "\n" + use("t1"), "t1"},
		"answered":            {use("t1") + result("t1", `{"answers":{"Which?":"A"}}`), ""},
		"cancelled":           {use("t1") + result("t1", `"User rejected tool use"`), ""},
		"left behind":         {use("t1") + `{"type":"user","message":{"content":"go on"}}` + "\n", ""},
		"the next one":        {use("t1") + result("t1", `{}`) + use("t2"), "t2"},
		"two at once":         {use("t1") + use("t2"), "t1"},
		"another tool's end":  {use("t1") + result("x", `{}`), "t1"},
		"a subagent's":        {strings.Replace(use("t1"), `{"type"`, `{"isSidechain":true,"type"`, 1), ""},
		"a note of the setup": {use("t1") + `{"type":"user","isMeta":true,"message":{"content":"note"}}` + "\n", "t1"},
	} {
		q, _ := asked([]byte(k.text))
		if got := ""; q != nil && q.ID != k.open || q == nil && k.open != got {
			t.Errorf("%s: %+v, want %q", name, q, k.open)
		}
	}
	if _, over := asked([]byte(use("t1") + result("t1", `{"answers":{"Which?":"A"}}`))); over["t1"]["Which?"] != "A" {
		t.Errorf("%v", over)
	}
}

func TestCheckAnswers(t *testing.T) {
	t.Parallel()
	q := ask("q", colour, toppings)
	type a = fleetapi.ChatAnswerPart
	ok := a{Choices: []string{"Cheese"}}
	for name, in := range map[string][]a{
		"too few":          {{Choices: []string{"Red"}}},
		"no such option":   {{Choices: []string{"Green"}}, ok},
		"two of one":       {{Choices: []string{"Red", "Blue"}}, ok},
		"option and words": {{Choices: []string{"Red"}, Text: "dark"}, ok},
		"twice":            {{Choices: []string{"Red"}}, {Choices: []string{"Basil", "Basil"}}},
		"nothing":          {{Choices: []string{"Red"}}, {}},
		"only keys":        {{Text: "\x1b\x03"}, ok},
		"too long":         {{Text: strings.Repeat("a", askText+1)}, ok},
		"the placeholder":  {{Text: askOther}, ok},
	} {
		if _, err := checkAnswers(q, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := checkAnswers(q, []a{{Text: " teal\x1b[A\r"}, {Choices: []string{"Basil", "Cheese"}, Text: "nuts"}})
	if err != nil || got[0].Text != "teal[A" || wanted(toppings, got[1]) != "Cheese, Basil, nuts" {
		t.Errorf("%+v %v", got, err)
	}
}

// askDesk is a test desk whose claude shows q's dialog as Claude Code draws
// it and writes the answers to its transcript.
func askDesk(t *testing.T, q fleetapi.ChatQuestion, mode string) *testDesk {
	t.Helper()
	d := newTestDesk(t)
	b, _ := json.Marshal(q)
	file := filepath.Join(t.TempDir(), "q.json")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cdir := filepath.Join(d.home, ".claude")
	testexec.WriteScript(t, d.Claude, `#!/bin/sh
echo "$*" >> '`+d.claude+`'
id=$2
stty raw -echo
mkdir -p '`+cdir+`/sessions' '`+cdir+`/projects/x'
printf '{"pid":%d,"sessionId":"%s","status":"waiting","waitingFor":"input needed","name":"x"}\n' $$ "$id" > '`+cdir+`/sessions/'$$.json
FAKE_ASK='`+file+`' FAKE_ASK_MODE='`+mode+`' FAKE_ASK_LOG='`+cdir+`/projects/x/'$id.jsonl '`+bin+`' -test.run '^TestFakeAsk$'
`)
	return d
}

// TestFakeAsk is no test: it is the dialog that askDesk's claude shows.
func TestFakeAsk(t *testing.T) {
	file := os.Getenv("FAKE_ASK")
	if file == "" {
		t.Skip("the fake claude's, not a test")
	}
	var q fleetapi.ChatQuestion
	b, _ := os.ReadFile(file)
	if err := json.Unmarshal(b, &q); err != nil {
		t.Fatal(err)
	}
	f := &fakeAsk{garble: os.Getenv("FAKE_ASK_MODE") == "garble", q: q, sel: make([]int, len(q.Questions)), text: make([]string, len(q.Questions)), ticked: map[[2]int]bool{}}
	for i := range f.sel {
		f.sel[i] = -1
	}
	log := func(v any) {
		b, _ := json.Marshal(v)
		w, err := os.OpenFile(os.Getenv("FAKE_ASK_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			w.Write(append(b, '\n'))
			w.Close()
		}
	}
	type m = map[string]any
	var qs []m
	for _, p := range q.Questions {
		var os []m
		for _, o := range p.Options {
			os = append(os, m{"label": o.Label, "description": o.About})
		}
		qs = append(qs, m{"question": p.Text, "header": p.Header, "multiSelect": p.Multi, "options": os})
	}
	log(m{"type": "assistant", "message": m{"content": []m{{"type": "tool_use", "id": q.ID, "name": "AskUserQuestion", "input": m{"questions": qs}}}}})
	if os.Getenv("FAKE_ASK_MODE") == "permission" {
		fmt.Print("\x1b[?2004h\x1b[H\x1b[2J" + rule + "\r\n  Bash command\r\n\r\n  Do you want to proceed?\r\n  ❯ 1. Yes\r\n    2. No\r\n\r\n  ↑/↓ to navigate · enter to select · esc to cancel")
	} else {
		f.draw()
	}
	in := bufio.NewReader(os.Stdin)
	for {
		k, err := in.ReadByte()
		if err != nil {
			return
		}
		if os.Getenv("FAKE_ASK_MODE") == "permission" {
			log(m{"type": "system", "content": fmt.Sprintf("a key: %q", k)})
			continue
		}
		if f.key(k, in) {
			break
		}
		f.draw()
	}
	answers := m{}
	for i, p := range q.Questions {
		answers[p.Text] = f.answer(i)
	}
	log(m{"type": "user", "message": m{"content": []m{{"type": "tool_result", "tool_use_id": q.ID}}}, "toolUseResult": m{"answers": answers}})
	fmt.Print("\x1b[H\x1b[2J" + rule + "\r\n❯ \r\n" + rule + "\r\n")
	for {
		if _, err := in.ReadByte(); err != nil {
			return
		}
	}
}

type fakeAsk struct {
	garble  bool // draws words otherwise than they were pasted
	q       fleetapi.ChatQuestion
	at, cur int
	sel     []int // of a pick-one question; len(options) is one's own words
	text    []string
	ticked  map[[2]int]bool
}

func (f *fakeAsk) answer(i int) string {
	p := f.q.Questions[i]
	var a fleetapi.ChatAnswerPart
	for n, o := range p.Options {
		if f.ticked[[2]int{i, n}] || f.sel[i] == n {
			a.Choices = append(a.Choices, o.Label)
		}
	}
	if p.Multi || f.sel[i] == len(p.Options) {
		a.Text = f.text[i]
	}
	return wanted(p, a)
}

func (f *fakeAsk) draw() {
	var b strings.Builder
	n := len(f.q.Questions)
	line := func(format string, a ...any) {
		b.WriteString(strings.ReplaceAll(fmt.Sprintf(format, a...), "\n", "\r\n           ") + "\r\n")
	}
	line("%s", rule)
	if n == 1 {
		line("  Ask · %s", f.q.Questions[0].Header)
	} else {
		tabs := "  Ask"
		for i, p := range f.q.Questions {
			tabs += "  " + p.Header
			if f.answer(i) != "" {
				tabs += " ✔"
			}
		}
		line("%s   Submit", tabs)
	}
	line("")
	mark := func(row int) string {
		if f.cur == row {
			return "❯"
		}
		return " "
	}
	if f.at == n {
		for i, p := range f.q.Questions {
			line("  %s:   %s", p.Header, f.answer(i))
		}
		line("")
		line("  %s 1. Submit answers", mark(0))
		line("  %s 2. Cancel", mark(1))
	} else {
		p := f.q.Questions[f.at]
		line("  %s", p.Text)
		for i := range len(p.Options) + 1 {
			box, text, about := "", askOther, ""
			if i < len(p.Options) {
				text, about = p.Options[i].Label, p.Options[i].About
			} else if f.text[f.at] != "" {
				text = f.text[f.at]
				if f.garble {
					text = "?" + text
				}
			}
			if p.Multi {
				box = "[ ] "
				if f.ticked[[2]int{f.at, i}] || i == len(p.Options) && f.text[f.at] != "" {
					box = "[✔] "
				}
			}
			line("  %s %d. %s%s", mark(i), i+1, box, text)
			if about != "" {
				line("       %s", about)
			}
		}
		if p.Multi {
			end := "Next"
			if n == 1 {
				end = "Submit"
			}
			line("  %s    %s", mark(len(p.Options)+1), end)
		}
	}
	line("")
	fmt.Print("\x1b[?2004h\x1b[H\x1b[2J" + b.String() + "  ↑/↓ to navigate · enter to select · esc to cancel")
}

// key takes one key; true once the answers are sent.
func (f *fakeAsk) key(k byte, in *bufio.Reader) bool {
	n := len(f.q.Questions)
	rows, own, multi := 2, -1, false
	if f.at < n {
		p := f.q.Questions[f.at]
		own, multi = len(p.Options), p.Multi
		if rows = own + 1; multi {
			rows++
		}
	}
	page := func(to int) {
		if to >= 0 && to <= n && n > 1 {
			f.at, f.cur = to, 0
		}
	}
	switch {
	case k == 0x1b:
		in.ReadByte()
		switch c, _ := in.ReadByte(); c {
		case 'A':
			f.cur = max(f.cur-1, 0)
		case 'B':
			f.cur = min(f.cur+1, rows-1)
		case 'C':
			if f.cur != own {
				page(f.at + 1)
			}
		case 'D':
			if f.cur != own {
				page(f.at - 1)
			}
		case '2': // a bracketed paste
			in.ReadString('~')
			s, _ := in.ReadString('~')
			if f.cur == own {
				f.text[f.at] += strings.ReplaceAll(strings.TrimSuffix(s, "\x1b[201~"), "\r", "\n")
			}
		}
	case k == 0x15 && f.cur == own:
		f.text[f.at] = ""
	case k == '\r':
		switch {
		case f.at == n:
			return f.cur == 0
		case !multi:
			f.sel[f.at] = f.cur
		case f.cur < own:
			f.ticked[[2]int{f.at, f.cur}] = !f.ticked[[2]int{f.at, f.cur}]
			return false
		case f.cur == own:
			return false
		}
		if n == 1 {
			return true
		}
		page(f.at + 1)
	case f.cur == own && own >= 0:
		f.text[f.at] += string(rune(k))
	case k == ' ' && multi && f.cur < own:
		f.ticked[[2]int{f.at, f.cur}] = !f.ticked[[2]int{f.at, f.cur}]
	}
	return false
}

// asking starts a session on d and waits until its question is up.
func asking(t *testing.T, d *testDesk) (name string) {
	t.Helper()
	s := d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code", Command: "claude"})
	eventually(t, "the question", func() bool {
		r, err := d.asks(context.Background(), s.Name)
		if err != nil {
			return false
		}
		q, err := d.Question(context.Background(), r.User, r.Claude)
		screen, _ := d.screen(context.Background(), s.Name)
		return err == nil && q != nil && strings.Contains(screen, "esc to cancel")
	})
	return s.Name
}

func TestAnswer(t *testing.T) {
	t.Parallel()
	type a = fleetapi.ChatAnswerPart
	for name, k := range map[string]struct {
		q    fleetapi.ChatQuestion
		in   []a
		keys []string // what somebody pressed there before
	}{
		"two questions, several choices": {q: ask("t1", colour, toppings), in: []a{{Choices: []string{"Blue"}}, {Choices: []string{"Basil", "Cheese"}}}},
		"one's own words":                {q: ask("t1", colour), in: []a{{Text: "teal,\nif there is"}}},
		"choices and words":              {q: ask("t1", toppings), in: []a{{Choices: []string{"Olives"}, Text: "/nuts 2"}}},
		"half answered by another":       {q: ask("t1", colour, toppings), in: []a{{Text: "teal"}, {Choices: []string{"Olives"}}}, keys: []string{"Enter", "Space", "Down", "Down", "Down", "x", "y"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := askDesk(t, k.q, "")
			s := asking(t, d)
			for _, key := range k.keys {
				if _, err := d.Manager.tmux(context.Background(), "send-keys", "-t", "="+s+":", key); err != nil {
					t.Fatal(err)
				}
				time.Sleep(50 * time.Millisecond)
			}
			if err := d.Answer(context.Background(), s, "t1", k.in, nil); err != nil {
				screen, _ := d.screen(context.Background(), s)
				t.Fatalf("%v\n%s", err, screen)
			}
			if err := d.Answer(context.Background(), s, "t1", k.in, nil); !errors.Is(err, ErrNotAsked) {
				t.Errorf("a second time: %v", err)
			}
		})
	}
}

// A question that is over, a sender who no longer may, and another dialog than the question's get no key.
func TestAnswerPressesNothingElsewhere(t *testing.T) {
	t.Parallel()
	in := []fleetapi.ChatAnswerPart{{Choices: []string{"Red"}}}
	d := askDesk(t, ask("t1", colour), "permission")
	s := asking(t, d)
	gone := errors.New("no longer")
	if err := d.Answer(context.Background(), s, "t0", in, nil); !errors.Is(err, ErrNotAsked) {
		t.Errorf("a stale question: %v", err)
	}
	if err := d.Answer(context.Background(), s, "t1", in, func() error { return gone }); !errors.Is(err, gone) {
		t.Errorf("may: %v", err)
	}
	if err := d.Answer(context.Background(), s, "t1", in, nil); !errors.Is(err, ErrNotTaking) {
		t.Errorf("a permission's dialog: %v", err)
	}
	if err := d.Answer(context.Background(), "none", "t1", in, nil); !errors.Is(err, ErrNoSession) {
		t.Errorf("no session: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	r, err := d.asks(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := d.transcriptTail(context.Background(), "", r.Claude, askTail); err != nil || strings.Contains(string(b), "a key") {
		t.Errorf("%s %v", b, err)
	}
}

// A name the chat API asks for is that name or none: another would be outside what the caller may name.
func TestCreateExactly(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	c := fleetapi.DeskCreate{Name: "job-1", Dir: "~/code", Command: "claude", Exact: true}
	if s := d.create(c); s.Name != "job-1" {
		t.Errorf("made %q", s.Name)
	}
	if _, err := d.Create(context.Background(), c); !errors.Is(err, ErrTaken) {
		t.Errorf("taken: %v", err)
	}
	for _, name := range []string{"job.2", "   ", "", "job--2", "-job", "job-2\n", strings.Repeat("a", 65)} {
		c.Name = name
		if s, err := d.Create(context.Background(), c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %q %v", name, s.Name, err)
		}
	}
}

func resize(t *testing.T, d *testDesk, s string, w, h int) {
	t.Helper()
	if _, err := d.Manager.tmux(context.Background(), "resize-window", "-t", "="+s+":", "-x", strconv.Itoa(w), "-y", strconv.Itoa(h)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
}

// One's own words of every kind land, or are refused with the dialog as it was.
func TestAnswerInOnesOwnWords(t *testing.T) {
	t.Parallel()
	refused := map[string]bool{"2000 bytes small": true, "wide small": true}
	sem := make(chan struct{}, 4)
	for name, text := range map[string]string{
		"2000 bytes":    strings.TrimSpace(strings.Repeat("word ", 400)),
		"wide":          strings.Repeat("日本語", 200),
		"30 lines":      strings.TrimSpace(strings.Repeat("line\n", 30)),
		"numbered list": "do this:\n1. one\n2. two\n3. three\n4. four\n5. five",
		"numbers wrap":  strings.Repeat("word ", 13) + "4. four " + strings.Repeat("word ", 12) + "5. five",
		"emoji":         "I ❤️ it ✔️ 👨‍👩‍👧",
		"invisible":     "a\u200bb\ufeffc\u00add\u202ee\u202cf",
		"marks":         "cafe\u0301 हिन्दी తెలుగు مرحبا",
		"cursor":        "❯ 1. Yes",
		"rule":          "────────────────",
		"footer":        "↑/↓ to navigate · esc to cancel",
	} {
		for _, size := range []string{"", " small"} {
			t.Run(name+size, func(t *testing.T) {
				t.Parallel()
				sem <- struct{}{}
				defer func() { <-sem }()
				d := askDesk(t, ask("t1", colour), "")
				s := asking(t, d)
				if size != "" {
					resize(t, d, s, 80, 24)
				}
				err := d.Answer(context.Background(), s, "t1", []fleetapi.ChatAnswerPart{{Text: text}}, nil)
				if !refused[name+size] {
					if err != nil {
						screen, _ := d.screen(context.Background(), s)
						t.Fatalf("%v\n%s", err, screen)
					}
					return
				}
				if !errors.Is(err, ErrNotTaking) {
					t.Fatalf("too long for its window: %v", err)
				}
				if screen, _ := d.screen(context.Background(), s); !strings.Contains(screen, "3. "+askOther) {
					t.Errorf("not as it was:\n%s", screen)
				}
				if err := d.Answer(context.Background(), s, "t1", []fleetapi.ChatAnswerPart{{Choices: []string{"Red"}}}, nil); err != nil {
					t.Errorf("a choice after it: %v", err)
				}
			})
		}
	}
}

// Words that end like the dialog itself, below a list of boxes.
func TestAnswerWordsLikeTheDialogs(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"first\nSubmit\nlast", "x\nNext", "[ ] a\n[✔] b", "1. a\n2. b\n3. c\n4. d\n5. e"} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			d := askDesk(t, ask("t1", toppings), "")
			if err := d.Answer(context.Background(), asking(t, d), "t1", []fleetapi.ChatAnswerPart{{Text: text}}, nil); err != nil {
				t.Error(err)
			}
		})
	}
	// Own words that Claude Code wrapped onto lines that read like rows and the end.
	from := rule + "\n  Ask · Toppings\n\n  Which toppings go on it?\n    1. [ ] Cheese\n           soft\n    2. [ ] Olives\n           salty\n    3. [ ] Basil\n           green\n" +
		"  ❯ 4. [✔] one\n           5. five\n           Submit\n           more\n       Submit\n\n  ↑/↓ to navigate · enter to confirm · esc to cancel"
	v, err := readAsk(from, ask("t1", toppings))
	if err != nil || len(v.rows) != 4 || v.cursor != 3 || v.rows[3].text != "one5.fiveSubmitmore" {
		t.Errorf("%+v %v", v, err)
	}
}

// An answer that fails on its way takes its ticks and words back.
func TestAFailedAnswerIsTakenBack(t *testing.T) {
	t.Parallel()
	d := askDesk(t, ask("t1", toppings, colour), "garble")
	s := asking(t, d)
	if _, err := d.Manager.tmux(context.Background(), "send-keys", "-t", "="+s+":", "Down", "Space"); err != nil { // somebody ticked Olives
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	err := d.Answer(context.Background(), s, "t1", []fleetapi.ChatAnswerPart{{Choices: []string{"Cheese", "Basil"}}, {Text: "teal"}}, nil)
	if !errors.Is(err, ErrNotTaking) {
		t.Fatalf("%v", err)
	}
	screen, _ := d.screen(context.Background(), s)
	v, err := readAsk(fromRule(screen), ask("t1", toppings, colour))
	if err != nil || v.at != 0 || v.rows[0].checked || !v.rows[1].checked || v.rows[2].checked {
		t.Errorf("%+v %v\n%s", v, err, screen)
	}
	if _, err := d.Manager.tmux(context.Background(), "send-keys", "-t", "="+s+":", "Right"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "no words on the second", func() bool {
		screen, _ := d.screen(context.Background(), s)
		return strings.Contains(screen, "3. "+askOther)
	})
}

// Two questions that read alike cannot be told apart: refused at once, and nobody waits.
func TestTwinQuestions(t *testing.T) {
	t.Parallel()
	d := askDesk(t, ask("t1", colour, colour), "")
	s, at := asking(t, d), time.Now()
	err := d.Answer(context.Background(), s, "t1", []fleetapi.ChatAnswerPart{{Choices: []string{"Red"}}, {Choices: []string{"Blue"}}}, nil)
	if !errors.Is(err, ErrNotTaking) || time.Since(at) > 5*time.Second {
		t.Errorf("%v after %v", err, time.Since(at))
	}
}

func TestOneOfManyAnswers(t *testing.T) {
	t.Parallel()
	d := askDesk(t, ask("t1", colour, toppings), "")
	s := asking(t, d)
	var wg sync.WaitGroup
	var won atomic.Int32
	for n := range 6 {
		wg.Go(func() {
			err := d.Answer(context.Background(), s, "t1", []fleetapi.ChatAnswerPart{{Choices: []string{[]string{"Red", "Blue"}[n%2]}}, {Choices: []string{[]string{"Cheese", "Olives", "Basil"}[n%3]}}}, nil)
			if err == nil {
				won.Add(1)
			} else if !errors.Is(err, ErrNotAsked) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Errorf("%d answers landed", won.Load())
	}
}

// draftDesk has a session whose input box holds draft, as it is drawn, and logs its keys.
func draftDesk(t *testing.T, draft string) (d *testDesk, name, got string) {
	t.Helper()
	d, got = newTestDesk(t), filepath.Join(t.TempDir(), "typed")
	cdir := filepath.Join(d.home, ".claude")
	testexec.WriteScript(t, d.Claude, `#!/bin/sh
id=$2
stty raw -echo
printf '\033[?2004h\033[H\033[2J`+rule+`\r\n❯ '
printf '`+draft+`'
printf '\033[0m\r\n`+rule+`\r\n'
mkdir -p '`+cdir+`/sessions'
printf '{"pid":%d,"sessionId":"%s","status":"idle","name":"x"}\n' $$ "$id" > '`+cdir+`/sessions/'$$.json
cat > '`+got+`'
`)
	s := d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code"})
	eventually(t, "its box", func() bool {
		screen, _ := d.screen(context.Background(), s.Name)
		starting, err := d.takes(context.Background(), s.Name)
		return strings.Count(screen, "──") > 1 && !starting && err == nil
	})
	return d, s.Name, got
}

// What somebody has half typed is not sent with a message, nor added to.
func TestSayLeavesADraftAlone(t *testing.T) {
	t.Parallel()
	for _, draft := range []string{"delete the old backups, but first", "x", `\033[7md\033[0melete`, `one\r\n  \033[2mdim\033[0m two`, "[Pasted text #1 +20 lines]"} {
		t.Run(draft, func(t *testing.T) {
			t.Parallel()
			d, s, got := draftDesk(t, draft)
			err := d.Say(context.Background(), s, "[ram@example.com] hello", nil)
			if !errors.Is(err, ErrNotTaking) || !strings.Contains(err.Error(), "somebody is typing there") {
				t.Errorf("%v", err)
			}
			time.Sleep(200 * time.Millisecond)
			if keys := typed(got); keys != "" {
				t.Errorf("keys %q", keys)
			}
		})
	}
}

// Claude Code's own suggestion stands in the box dim, its first letter under the cursor.
func TestSayOverASuggestion(t *testing.T) {
	t.Parallel()
	d, s, got := draftDesk(t, `\033[7mr\033[0;2mun the tests`)
	_ = d.Say(context.Background(), s, "hello", nil) // this box never changes, so it cannot be seen to be sent
	if keys := typed(got); !strings.Contains(keys, "\x1b[200~hello \x1b[201~") {
		t.Errorf("keys %q", keys)
	}
}

func TestUndim(t *testing.T) {
	t.Parallel()
	screen, l := undim("\x1b[38;5;2;7mA\x1b[0m b  \n❯\u00a0\x1b[7mr\x1b[0;2mun\x1b[0m\n\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\\n\x1b[48;2;1;2;3m \x1b[22m\n\n")
	if screen != "A b\n❯\u00a0run\nlink" || len(l) != 3 || l[0] != (dimLine{typed: true}) || l[1] != (dimLine{dim: true}) || l[2] != (dimLine{typed: true}) {
		t.Errorf("%q %+v", screen, l)
	}
}

// Every user of the host may read a command line: no words of a question, an answer, a message or a screen are in one.
func TestNoWordsInACommandLine(t *testing.T) {
	t.Parallel()
	d := askDesk(t, ask("t1", colour), "")
	s := asking(t, d)
	real, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	log, slow := filepath.Join(t.TempDir(), "argv"), filepath.Join(t.TempDir(), "tmux")
	// While tmux runs, its parent is the script that was given the screen.
	testexec.WriteScript(t, slow, "#!/bin/sh\ncat /proc/$PPID/cmdline /proc/$$/cmdline >> '"+log+"'\nexec "+real+" \"$@\"\n")
	d.Tmux = slow
	if err := d.Answer(context.Background(), s, "t1", []fleetapi.ChatAnswerPart{{Text: "SECRETWORDS"}}, nil); err != nil {
		t.Fatal(err)
	}
	b := typed(log)
	if !strings.Contains(b, "want=$(cat)") {
		t.Errorf("the script was not seen: %.300q", b)
	}
	for _, w := range []string{"SECRETWORDS", "Which colour"} {
		if strings.Contains(b, w) {
			t.Errorf("%q is in a command line", w)
		}
	}
	x, name, _ := draftDesk(t, `\033[2mSUGGESTED`)
	log = filepath.Join(t.TempDir(), "argv")
	testexec.WriteScript(t, slow, "#!/bin/sh\ncat /proc/$PPID/cmdline /proc/$$/cmdline >> '"+log+"'\nexec "+real+" \"$@\"\n")
	x.Tmux = slow
	_ = x.Say(context.Background(), name, "SECRETWORDS", nil)
	if b := typed(log); !strings.Contains(b, "want=$(cat)") || strings.Contains(b, "SECRETWORDS") || strings.Contains(b, "SUGGESTED") {
		t.Errorf("a message: %.400q", b)
	}
}

// No recorded screen of another kind passes for a question's dialog.
func TestReadAskOnOtherScreens(t *testing.T) {
	t.Parallel()
	l, err := filepath.Glob("../reconcile/testdata/screens/*.txt")
	if err != nil || len(l) == 0 {
		t.Fatal(l, err)
	}
	for _, p := range l {
		b, _ := os.ReadFile(p)
		if _, err := readAsk(fromRule(string(b)), ask("t1", colour, toppings)); err == nil {
			t.Errorf("%s is taken for the question", filepath.Base(p))
		}
	}
}
