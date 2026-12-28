package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// A turn in which a shell, a sub-agent or another server was used may have left
// something running that has the process's token. The next turn of somebody with
// other rights is answered in a new run of the same conversation; anybody else
// goes on in the one there is.
func TestAProcessIsNotSharedWithWhatAnotherTurnLeft(t *testing.T) {
	script := `#!/bin/sh
while read -r line; do
  echo "$line" >> "$HEARD"
  case "$line" in
    *shell*) echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"x","run_in_background":true}}]}}' ;;
    *look*) echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"x"}}]}}' ;;
  esac
  echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0.1,"usage":{"input_tokens":1,"output_tokens":1}}'
done
`
	group := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
	other := memory.ChatSource("whatsapp", "main", "2@g.us", "ravi", "m2", time.Now())
	mine := memory.Internal("app")
	for _, c := range []struct {
		name        string
		first, then memory.Source
		says        string
		apart       bool
		restarts    bool
	}{
		{"a group's shell, then the operator", group, mine, "shell", true, true},
		{"a group's shell, then another group", group, other, "shell", true, true},
		{"nobody's shell, then the operator", memory.Source{}, mine, "shell", true, true},
		{"a group's shell, then the same group", group, group, "shell", true, false},
		{"a group's shell, then nobody known", group, memory.Source{}, "shell", true, false},
		{"the operator's shell, then a group", mine, group, "shell", true, false},
		{"a group only read a file", group, mine, "look", true, false},
		{"the rule is not in force", group, mine, "shell", false, false},
	} {
		heard := filepath.Join(t.TempDir(), "heard")
		var runs []string
		sup := New(Config{Binary: writeScript(t, script), WorkdirRoot: t.TempDir(), MaxLive: 4, Env: append(os.Environ(), "HEARD="+heard),
			Policies:   map[string]Policy{"agent": {TurnTimeout: 5 * time.Second, Idle: time.Minute}},
			SessionEnv: func(_, _, run string) []string { runs = append(runs, run); return nil },
			KeepApart:  func() bool { return c.apart },
		}, newMemStore(), NewBreaker(0.95, nil), testLog{t}, nil)
		if _, err := sup.SendWith(memory.WithSource(t.Context(), c.first), "k", "agent", c.says, Options{}); err != nil {
			t.Fatal(c.name, err)
		}
		if _, err := sup.SendWith(memory.WithSource(t.Context(), c.then), "k", "agent", "and now", Options{}); err != nil {
			t.Fatal(c.name, err)
		}
		if restarted := len(runs) == 2; restarted != c.restarts {
			t.Errorf("%s: %d runs", c.name, len(runs))
		}
		if c.restarts && sup.TurnContext(runs[0]) != nil {
			t.Errorf("%s: what the first turn left still answers somebody", c.name)
		}
		if raw, _ := os.ReadFile(heard); strings.Contains(string(raw), "1 background command(s)") != c.restarts {
			t.Errorf("%s: the turn was told %s", c.name, raw)
		}
		sup.Shutdown()
	}
}

// A session that is busy cannot be started over: the turn that waits for it is
// then nobody's.
func TestATurnBesideLeftoversIsNobodys(t *testing.T) {
	script := `#!/bin/sh
while read -r line; do
  case "$line" in *shell*) echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Agent","input":{}}]}}' ;; esac
  sleep 1
  echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0.1,"usage":{"input_tokens":1,"output_tokens":1}}'
done
`
	runs := make(chan string, 4)
	sup := New(Config{Binary: writeScript(t, script), WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
		Policies:   map[string]Policy{"agent": {TurnTimeout: 9 * time.Second, Idle: time.Minute}},
		SessionEnv: func(_, _, run string) []string { runs <- run; return nil },
		KeepApart:  func() bool { return true },
	}, newMemStore(), NewBreaker(0.95, nil), testLog{t}, nil)
	t.Cleanup(sup.Shutdown)
	group := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
	done := make(chan error, 2)
	send := func(from memory.Source, text string) {
		_, err := sup.SendWith(memory.WithSource(t.Context(), from), "k", "agent", text, Options{})
		done <- err
	}
	go send(group, "shell")
	run := <-runs
	on := func() (from memory.Source, running bool) {
		if ctx := sup.TurnContext(run); ctx != nil {
			return memory.SourceFrom(ctx), true
		}
		return from, false
	}
	for until := time.Now().Add(8 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if from, running := on(); running && from.Conversation == group.Conversation {
			break
		} else if time.Now().After(until) {
			t.Fatal("the first turn does not run")
		}
	}
	go send(memory.Internal("app"), "and now")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	seen := false
	for ended := false; !ended; time.Sleep(5 * time.Millisecond) {
		select {
		case err := <-done:
			if ended = true; err != nil {
				t.Fatal(err)
			}
		default:
			from, running := on()
			seen = seen || running
			if from.Operator {
				t.Fatal("what the group's turn left is answered as the operator")
			}
		}
	}
	if !seen || len(runs) != 0 {
		t.Errorf("the second turn was seen: %v, and %d more runs", seen, len(runs))
	}
}
