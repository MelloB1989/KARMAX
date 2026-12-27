package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// What claude -p prints when nothing was sent, taken from the real one against an API that answers each way.
const (
	saysItsOwn = `{"type":"assistant","message":{"content":[{"type":"text","text":"I cannot pass this on."}]}}
{"type":"result","subtype":"success","is_error":false,"result":"I cannot pass this on.","stop_reason":"end_turn","terminal_reason":"completed","api_error_status":null}`
	stoppedOver = `{"type":"result","subtype":"success","is_error":true,"result":"API Error: safeguards flagged this message","stop_reason":"refusal","terminal_reason":"api_error","api_error_status":null}`
	outOfTurns  = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"l","name":"ListAgents","input":{}}]}}
{"type":"result","subtype":"error_max_turns","is_error":true,"stop_reason":"tool_use","terminal_reason":"max_turns","api_error_status":null}`
	tooLong    = `{"type":"result","subtype":"success","is_error":true,"result":"Prompt is too long","stop_reason":"stop_sequence","terminal_reason":"prompt_too_long","api_error_status":400}`
	badRequest = `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 400 Output blocked","stop_reason":"stop_sequence","terminal_reason":"api_error","api_error_status":400}`
	noCredit   = `{"type":"assistant","error":"billing_error","message":{"content":[{"type":"text","text":"Credit balance is too low"}]}}
{"type":"result","subtype":"success","is_error":true,"result":"Credit balance is too low","stop_reason":"stop_sequence","terminal_reason":"api_error","api_error_status":400}`
	notLoggedIn  = `{"type":"result","subtype":"success","is_error":true,"result":"Not logged in","stop_reason":"stop_sequence","terminal_reason":"api_error","api_error_status":null}`
	accountLimit = `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 429 limit","stop_reason":"stop_sequence","terminal_reason":"api_error","api_error_status":429}`
	retries      = `{"type":"system","subtype":"api_retry","attempt":4,"max_retries":10,"error_status":529,"error":"overloaded"}`
	started      = `{"type":"system","subtype":"init"}`
)

// A model that sends nothing is the message's end only where that is the message's doing, and counts against it only
// where it may be: a login, a limit or an API that is down says nothing about the message.
func TestARelayThatSendsNothingSaysWhoseFaultItIs(t *testing.T) {
	t.Parallel()
	exit1 := errors.New("exit status 1")
	for name, tc := range map[string]struct {
		out         string
		err         error
		over, count bool
		calls       int
	}{
		"it answers in its own words":     {saysItsOwn, nil, true, false, 2},
		"it is stopped over the message":  {stoppedOver, exit1, true, false, 2},
		"it uses up its turns":            {outOfTurns, exit1, true, false, 2},
		"it cannot take so much":          {tooLong, exit1, true, false, 2},
		"it tried another, and gave up":   {strings.Replace(relayStream("agent-05", false, "no"), "\n{\"type\":\"result\"", "\n{\"type\":\"was\"", 1) + "\n" + saysItsOwn, nil, true, false, 2},
		"the API does not take it":        {badRequest, exit1, false, true, 1},
		"its time is over":                {started, context.DeadlineExceeded, false, true, 1},
		"its time is over, the API down":  {started + "\n" + retries, context.DeadlineExceeded, false, false, 1},
		"fleetd stops":                    {started, context.Canceled, false, false, 1},
		"no credit":                       {noCredit, exit1, false, false, 1},
		"no login":                        {notLoggedIn, exit1, false, false, 1},
		"the account's limit":             {accountLimit, exit1, false, false, 1},
		"it could not start":              {"", exit1, false, false, 1},
		"the receiver does not take it":   {relaySaid("agent-03", "x", false) + saysItsOwn, nil, false, false, 1},
		"not taken, then its time's over": {relaySaid("agent-03", "x", false), context.DeadlineExceeded, false, false, 1},
	} {
		n := 0
		r := &fakeRunner{answer: func([]string) (string, error) { n++; return tc.out, tc.err }}
		err := newAgent(r).Relay(context.Background(), "agent-03", "operator", "go")
		if err == nil || errors.Is(err, ErrOtherWords) != tc.over || errors.Is(err, ErrUnsent) != tc.count || n != tc.calls {
			t.Errorf("%s: %v after %d calls", name, err, n)
		}
	}
}

func TestAsFileLaysAShortMessageDown(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func([]string) (string, error) { return relaySaid("agent-03", "@given", true), nil }}
	a := newAgent(r)
	a.RelayDir = t.TempDir()
	_ = a.Relay(AsFile(context.Background()), "agent-03", "operator", "a short one")
	prompt := r.stdins[len(r.stdins)-1]
	files, _ := filepath.Glob(filepath.Join(a.RelayDir, "messages", "*"))
	if len(files) != 1 || strings.Contains(prompt, "a short one") || !strings.Contains(prompt, files[0]) {
		t.Fatalf("files %q, prompt %.300q", files, prompt)
	}
	if b, _ := os.ReadFile(files[0]); string(b) != "a short one" {
		t.Fatalf("the file has %q", b)
	}
}

// halfRunner is a container whose unpacking stops halfway: part of the file is there.
type halfRunner struct {
	*fakeRunner
	work string
	tars int
}

func (h *halfRunner) Stream(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error) {
	for i, a := range argv {
		if a == "sh" {
			argv = argv[i:]
			break
		}
	}
	if stdin != nil {
		h.tars++
		var part strings.Builder
		_, _ = io.CopyN(&part, stdin, 700) // the header and a little of the text
		stdin = strings.NewReader(part.String())
	}
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Env, c.Stdin, c.Stdout = []string{"PATH=/usr/bin:/bin", "FLEET_WORK=" + h.work}, stdin, stdout
	if err := c.Run(); err != nil {
		return target.Result{Exit: 2}, nil
	}
	return target.Result{}, nil
}

// A message file that could not be written whole does not stay, and nothing beside it goes.
func TestAHalfWrittenMessageFileGoes(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	dir := filepath.Join(work, "inbox", "messages")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "message-"+strings.Repeat("A", 26)+".txt")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &halfRunner{fakeRunner: &fakeRunner{}, work: work}
	a := &Agent{Name: "agent-03", C: target.Container{Exec: []string{"docker"}, Name: "agent-03", Runner: h}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, laid := a.inFile(ctx, strings.Repeat("a long line\n", 3000)); laid || h.tars != 1 {
		t.Fatalf("laid %v after %d tars", laid, h.tars)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 1 || left[0] != other {
		t.Fatalf("left: %q", left)
	}
}
