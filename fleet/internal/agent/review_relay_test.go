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

// The review of relays to exactly one session: what fails here is a finding, what passes is a try that did not break it.

// The gate refuses every other name before the call goes out. A relay that is cut between its try and the
// refusal has reached nobody, so its message has to stay one that is sent again.
func TestReviewCutBeforeTheRefusalIsSeen(t *testing.T) {
	t.Parallel()
	tried := strings.Join(strings.Split(relayStream("agent-03 work continuation", true, "x"), "\n")[:2], "\n") + "\n"
	r := &fakeRunner{names: []string{"agent-03", "agent-03 work continuation"}, answer: func([]string) (string, error) {
		return tried, context.DeadlineExceeded
	}}
	if err := newAgent(r).Relay(context.Background(), "agent-03", "operator", "go"); err == nil || errors.Is(err, ErrWrongSession) {
		t.Errorf("said to be in another session, so it is never sent again: %v", err)
	}
}

// localRunner runs what goes into a container here instead.
type localRunner struct{ env []string }

func (l localRunner) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	for i, a := range argv {
		if a == "sh" || a == "claude" {
			argv = argv[i:]
			break
		}
	}
	// Through env, so that claude is looked for in the PATH given here: exec.Command would find the real one.
	cmd := exec.CommandContext(ctx, "env", append(append([]string{"-i"}, l.env...), argv...)...)
	cmd.Stdin = stdin
	return cmd.Output()
}

// relayHere is an agent whose claude is a script: it lists what is in the file list, and says it sent.
func relayHere(t *testing.T, list string, extra string) (a *Agent, file string) {
	t.Helper()
	bin, run := t.TempDir(), t.TempDir()
	file = filepath.Join(t.TempDir(), "list")
	stream := file + ".stream"
	for name, text := range map[string]string{file: list, stream: relayStream("agent-03", true, "sent")} {
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\nif [ \"$1\" = agents ]; then " + extra + " cat " + file + "; exit; fi\n" + `
words=$(sed -n '/^<message-[A-Z2-7]*>$/,/^<\/message-/p' | sed -e '1d;$d' -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/$/\\n/' | tr -d '\n')
while IFS= read -r l; do case $l in *'"@given"'*) l="${l%%'"@given"'*}\"$words\"${l#*'"@given"'}" ;; esac; printf '%s\n' "$l"; done <` + stream + "\n" // it sends what it was given
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + bin + ":/usr/bin:/bin", "XDG_RUNTIME_DIR=" + run}
	return &Agent{Name: "agent-03", C: target.Container{Exec: []string{"docker"}, Name: "agent-03", Runner: localRunner{env}}}, file
}

// A session that began after the list was kept is found within the pauses of the daemon's relay (5 s and 15 s).
func TestReviewASessionThatHasJustStarted(t *testing.T) {
	t.Parallel()
	a, file := relayHere(t, `[{"pid":1,"kind":"interactive","name":"agent-10"}]`, "")
	ctx := context.Background()
	if err := a.Relay(ctx, "agent-03", "operator", "go"); !errors.Is(err, ErrNoSession) {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`[{"pid":1,"name":"agent-10"},{"pid":2,"name":"agent-03"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	var err error
	for _, d := range []time.Duration{5 * time.Second, 15 * time.Second} {
		time.Sleep(d)
		if err = a.Relay(ctx, "agent-03", "operator", "go"); err == nil {
			return
		}
	}
	t.Errorf("not found after 20 s: %v", err)
}

// Lists as they may come: what cannot be read never says that nobody is there.
func TestReviewOddLists(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		list, extra string
		ok, none    bool
	}{
		"a line before it":    {"A new version is there\n" + `[{"name":"agent-03"}]`, "", true, false},
		"on stderr":           {`[{"name":"agent-03"}]`, "echo '[warn] x' >&2;", true, false},
		"other fields":        {`[{"pid":1,"name":"agent-03","kind":"interactive","waitingFor":null,"new":{"a":[1]}}]`, "", true, false},
		"no name in some":     {`[{"pid":1},{"pid":2,"name":null},{"name":"agent-03"}]`, "", true, false},
		"slow":                {`[{"name":"agent-03"}]`, "sleep 2;", true, false},
		"nobody":              {`[]`, "", false, true},
		"empty":               {``, "", false, false},
		"cut":                 {`[{"name":"agent-03"},{"na`, "", false, false},
		"an object now":       {`{"sessions":[{"name":"agent-03"}]}`, "", false, false},
		"it fails":            {`[{"name":"agent-03"}]`, "exit 1;", false, false},
		"a pid that is text":  {`[{"pid":"7","name":"agent-03"}]`, "", false, false},
		"a background double": {`[{"name":"agent-03","kind":"interactive"},{"name":"helper","kind":"background"}]`, "", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, _ := relayHere(t, tc.list, tc.extra)
			err := a.Relay(context.Background(), "agent-03", "operator", "go")
			if (err == nil) != tc.ok || errors.Is(err, ErrNoSession) != tc.none {
				t.Errorf("%v", err)
			}
		})
	}
}
