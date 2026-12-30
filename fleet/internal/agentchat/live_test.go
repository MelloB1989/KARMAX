package agentchat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

const madeUpKey = "sk-made-up-0123456789"

func says(text string) string {
	b, _ := json.Marshal(text)
	return `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + string(b) + `}},"parent_tool_use_id":null}` + "\n"
}

const begins = `{"type":"stream_event","event":{"type":"message_start"},"parent_tool_use_id":null}` + "\n"

// toolRound is a tool's use and its result, after which the next message begins.
const toolRound = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"x"}}]},"parent_tool_use_id":null}` + "\n" +
	`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"code"}]},"parent_tool_use_id":null}` + "\n" + begins

// heard is all that a reader ever shows of what is written to it.
func heard(lines ...string) (shown []Live, leak bool) {
	r := &reader{turn: "1-1", tell: func(l Live) { shown = append(shown, l) }, end: func() {}, lent: func() keys { return nil }}
	for _, l := range lines {
		if _, err := io.WriteString(r, l); err != nil {
			break
		}
	}
	return shown, r.leak
}

// Wherever a key is cut, and whatever the cuts come between, no part of it is shown.
func TestAKeyInPiecesIsNotShown(t *testing.T) {
	t.Parallel()
	const before = "The words before it. "
	for at := range len(madeUpKey) + 1 {
		for name, between := range map[string]string{"two deltas": "", "two messages": begins, "a tool round": toolRound} {
			shown, leak := heard(madeUpKey+"\nshort-key\n\n", begins, says(before), says(madeUpKey[:at]), between, says(madeUpKey[at:]), says(strings.Repeat(" and after", 20)))
			if !leak {
				t.Errorf("cut at %d by %s: not seen", at, name)
			}
			for _, l := range shown {
				if !strings.HasPrefix(before, l.Text) {
					t.Errorf("cut at %d by %s: shows %q", at, name, l.Text)
				}
			}
		}
	}
	var one []string
	for _, c := range madeUpKey {
		one = append(one, says(string(c)))
	}
	if shown, leak := heard(append([]string{madeUpKey + "\n\n", begins, says(before)}, one...)...); !leak || len(shown) == 0 || !strings.HasPrefix(before, shown[len(shown)-1].Text) {
		t.Errorf("a letter at a time: %v %+v", leak, shown)
	}
	tool := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"` + madeUpKey + `"}}]}}` + "\n"
	if shown, leak := heard(madeUpKey+"\n\n", tool); !leak || len(shown) != 0 {
		t.Errorf("in a tool's input: %v %+v", leak, shown)
	}
}

// A secret that is lent while the turn runs is held back from then on, in each form it may have.
func TestALentSecretInPiecesIsNotShown(t *testing.T) {
	t.Parallel()
	const secret, before = "made-up/lent secret+42", "It said: "
	all := forms(secret)
	for _, form := range all {
		for at := 1; at < len(form); at++ {
			for name, between := range map[string]string{"two deltas": "", "two messages": begins, "a tool round": toolRound} {
				var given keys
				var shown []Live
				r := &reader{turn: "1-1", tell: func(l Live) { shown = append(shown, l) }, end: func() {}, lent: func() keys { return given }}
				io.WriteString(r, "\n"+begins+says(before))
				given = all
				_, err := io.WriteString(r, says(form[:at])+between)
				given = nil // the turn is over, and what it wrote is still read
				if err == nil {
					_, err = io.WriteString(r, says(form[at:])+says(" and more"))
				}
				if err == nil || !r.leak {
					t.Errorf("%q cut at %d by %s: not seen", form, at, name)
				}
				for _, l := range shown {
					if !strings.HasPrefix(before, l.Text) {
						t.Errorf("%q cut at %d by %s: shows %q", form, at, name, l.Text)
					}
				}
			}
		}
	}
}

func TestWhatATurnSays(t *testing.T) {
	t.Parallel()
	long := `{"type":"user","message":{"content":"` + strings.Repeat("x", liveLine) + `"}}` + "\n"
	shown, leak := heard("\n", begins, says("Let me "), says("look."),
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Let me look."}]}}`+"\n",
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"x"}}]}}`+"\n",
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"code"}]}}`+"\n",
		long, "no json\n", strings.Replace(says("of a helper"), `:null}`, `:"t9"}`, 1), begins, says("It is é."))
	if leak || len(shown) != 7 { // two of them are that it thinks after the tool, and no more
		t.Fatalf("%v %+v", leak, shown)
	}
	last := shown[6]
	for i := range last.Tools { // TestTheStreamTellsOfCalls has these
		last.Tools[i].Call = nil
	}
	if shown[1].Text != "Let me look." || shown[1].Said != 1 || last.Text != "It is é." || last.Said != 2 || last.Turn != "1-1" || !shown[4].Thinks || last.Thinks ||
		fmt.Sprint(last.Tools) != `[{t1 Read {"file_path":"x"} running <nil>} {t1 Read {"file_path":"x"} done <nil>}]` {
		t.Errorf("%+v", shown)
	}
}

func (l local) Stream(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error) {
	i := 0
	for argv[i] != "box" {
		i++
	}
	return target.Exec{}.Stream(ctx, append([]string{"env", "-i"}, append(append([]string{}, l.env...), argv[i+1:]...)...), stdin, stdout)
}

// saysClaude is a stand-in for claude -p that says what is in $HOME/say as it comes, until $HOME/end is there.
const saysClaude = `
case "$*" in *"--output-format stream-json --verbose --include-partial-messages"*) ;; *) echo "asked for no stream: $*"; exit 1;; esac
cat > /dev/null
: > "$HOME/say"
tail -n +1 -s 0.05 -f "$HOME/say" & p=$!
while [ ! -e "$HOME/end" ]; do sleep 0.02; done
sleep 0.2; kill $p; exit 0
`

type growing struct {
	mu  sync.Mutex
	now Live
}

func (g *growing) set(l Live) { g.mu.Lock(); defer g.mu.Unlock(); g.now = l }
func (g *growing) get() Live  { g.mu.Lock(); defer g.mu.Unlock(); return g.now }

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within 10 s: %s", what)
		}
	}
}

// The scripts: a turn is read while it runs, its answer is found after what it said on the way, and nothing stays behind.
func TestATurnIsReadWhileItRuns(t *testing.T) {
	t.Parallel()
	for _, x := range []struct {
		name, first, last string
		leak              bool
	}{
		{"an answer", "Hello there, " + strings.Repeat("a word ", 10), "friend.", false},
		{"a key in two", "Hello there, " + strings.Repeat("a word ", 10) + madeUpKey[:9], madeUpKey[9:], true},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			h, _ := newBox(t, saysClaude, "CLAUDE_CODE_OAUTH_TOKEN="+madeUpKey)
			ctx := t.Context()
			turn := Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Session: "s1", Tools: custom.DefaultTools, Prompt: "hi", Files: "sum"}
			if err := h.Prepare(ctx, turn.Chat, turn.UID, laid(t, "sum")); err != nil {
				t.Fatal(err)
			}
			if err := h.Start(ctx, turn); err != nil {
				t.Fatal(err)
			}
			home := h.Base + "/agent-1/home"
			write := func(file, text string) {
				if out, err := exec.Command("sh", "-c", `printf %s "$2" >> "$1"`, "sh", home+"/"+file, text).CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			}
			until(t, "claude runs", func() bool { return exec.Command("test", "-e", home+"/say").Run() == nil })
			var g, gone growing
			ended := make(chan error, 1)
			go func() {
				ended <- h.Tail(ctx, turn.Chat, turn.ID, &reader{turn: "5-1", tell: g.set, end: func() {}, lent: func() keys { return nil }})
			}()
			away, leave := context.WithCancel(ctx)
			left := make(chan error, 1)
			go func() {
				left <- h.Tail(away, turn.Chat, turn.ID, &reader{turn: "5-1", tell: gone.set, end: func() {}, lent: func() keys { return nil }})
			}()

			write("say", `{"type":"system","subtype":"init"}`+"\n"+begins+says(x.first))
			until(t, "words", func() bool { return g.get().Text != "" && gone.get().Text != "" })
			if got := g.get().Text; !strings.HasPrefix(x.first, got) || strings.Contains(got, "sk-") {
				t.Errorf("shows %q", got)
			}
			leave()
			select {
			case <-left:
			case <-time.After(5 * time.Second):
				t.Error("one that went away is still read for")
			}
			whole, _ := json.Marshal(x.first + x.last)
			write("say", says(x.last)+`{"type":"assistant","message":{"content":[{"type":"text","text":`+string(whole)+`}]}}`+"\n"+
				`{"type":"result","subtype":"success","is_error":false,"result":`+string(whole)+`}`+"\n")
			write("end", "x")
			select {
			case err := <-ended:
				if err != nil && !x.leak {
					t.Error(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the reading outlives the turn")
			}
			var s Seen
			until(t, "the end", func() bool { s, _ = h.Look(ctx, turn.Chat, turn.ID); return s.State == "done" })
			if s.Leak != x.leak || !x.leak && s.Text != x.first+x.last || strings.Contains(g.get().Text, "sk-") {
				t.Errorf("%+v, shown %q", s, g.get().Text)
			}
			until(t, "no process of a reading is left", func() bool {
				out, _ := exec.Command("ps", "-eo", "args").Output()
				return !bytes.Contains(out, []byte(h.Base))
			})
		})
	}
}

// What was said on the way is not taken for a result, and so not logged as an error.
func TestACutTurnTellsNothingOfItsWords(t *testing.T) {
	t.Parallel()
	h, _ := newBox(t, `cat > /dev/null; echo '{"type":"assistant","message":{"content":"private words"}}'; echo "it was cut" >&2; exit 1`+"\n")
	turn := Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Prompt: "hi", Files: "sum"}
	if err := h.Prepare(t.Context(), turn.Chat, turn.UID, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	var s Seen
	until(t, "the end", func() bool { s, _ = h.Look(t.Context(), turn.Chat, turn.ID); return s.State == "done" })
	if !strings.Contains(s.Err, "it was cut") || strings.Contains(s.Err, "private") {
		t.Errorf("%+v", s)
	}
}

// A turn that is slow to write its first line is followed all the same, not taken for one that said nothing.
func TestATurnIsFollowedFromItsStart(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, saysClaude)
	script(t, bin, "setsid", "sleep 1; exec \"$@\"\n")
	turn := Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Session: "s1", Tools: custom.DefaultTools, Prompt: "hi", Files: "sum"}
	if err := h.Prepare(t.Context(), turn.Chat, turn.UID, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	var g growing
	ended := make(chan error, 1)
	go func() {
		ended <- h.Tail(t.Context(), turn.Chat, turn.ID, &reader{turn: "5-1", tell: g.set, end: func() {}, lent: func() keys { return nil }})
	}()
	home := h.Base + "/agent-1/home"
	defer os.WriteFile(home+"/end", nil, 0o600)
	until(t, "claude runs", func() bool { _, err := os.Stat(home + "/say"); return err == nil })
	if err := os.WriteFile(home+"/say", []byte(begins+says("Hello there.")), 0o600); err != nil {
		t.Fatal(err)
	}
	until(t, "its words", func() bool { return g.get().Text == "Hello there." })
	if err := os.WriteFile(home+"/end", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

// Between a tool's result and the next words there may be many seconds: the turn says that the model thinks, whether or not it says so itself.
func TestATurnThinks(t *testing.T) {
	t.Parallel()
	block := func(kind string) string {
		return `{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"` + kind + `"}},"parent_tool_use_id":null}` + "\n"
	}
	use := func(id string) string {
		return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"Read","input":{}}]},"parent_tool_use_id":null}` + "\n"
	}
	result := func(id string) string {
		return `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `"}]},"parent_tool_use_id":null}` + "\n"
	}
	var now Live
	r := &reader{turn: "1-1", tell: func(n Live) { now = n }, end: func() {}, lent: func() keys { return nil }}
	for i, x := range []struct {
		line   string
		thinks bool
	}{
		{"\n", false}, {begins, false}, {block("thinking"), true}, {block("tool_use"), false}, {use("t1"), false}, {use("t2"), false},
		{result("t1"), false}, {result("t2"), true}, {begins, true}, {block("text"), false}, {says("It is so."), false},
	} {
		if _, err := r.Write([]byte(x.line)); err != nil {
			t.Fatal(err)
		}
		if now.Thinks != x.thinks {
			t.Errorf("after line %d: thinks %v", i, now.Thinks)
		}
	}
}
