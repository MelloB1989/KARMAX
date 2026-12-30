package hosts

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func cmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Cmd(soon(t), args, &out)
	return out.String(), err
}

// Two made-up hosts and a slow third one, by the commands alone. Nothing that
// any of them prints has a token.
func TestTheHostsCommands(t *testing.T) {
	b := emptyBook(t)
	old := listWait
	listWait = 700 * time.Millisecond
	t.Cleanup(func() { listWait = old })
	var slow atomic.Bool
	third := desk("made-up-token-c", "")
	boxes := map[string]*box{"box-a": newBox(t, desk("made-up-token-a", "")), "box-b": newBox(t, desk("made-up-token-b", "")),
		"box-c": newBox(t, func(w http.ResponseWriter, r *http.Request) {
			if slow.Load() {
				<-r.Context().Done()
				return
			}
			third(w, r)
		})}
	machines := map[string]string{}
	for n, x := range boxes {
		machines[n] = t.TempDir()
		put(t, filepath.Join(machines[n], "relay"), addr(x))
		put(t, filepath.Join(machines[n], fleetdToken), "made-up-token-"+n[4:])
	}
	calls := madeUpSSH(t, machines)
	var all strings.Builder
	do := func(want string, args ...string) string {
		t.Helper()
		out, err := cmd(t, args...)
		if err != nil {
			out += "error: " + err.Error()
		}
		all.WriteString(out)
		if !strings.Contains(out, want) {
			t.Fatalf("hosts %s: %q, not %q", strings.Join(args, " "), out, want)
		}
		return out
	}
	do("no hosts saved: fleetctl hosts add")
	do("saved: box-a (ssh box-a), which knows you as full", "add", "--ssh", "box-a")
	do("saved: second (ssh box-b)", "add", "--name", "second", "--ssh", "box-b")
	do("saved: box-c (ssh box-c)", "add", "--ssh", "box-c", "--at", "127.0.0.1:7878")
	do("saved already", "add", "--ssh", "box-a")
	do("there is a host called second already", "add", "--ssh", "box-a", "--name", "second")
	do("Could not resolve hostname box-x", "add", "--ssh", "box-x")
	slow.Store(true)
	began := time.Now()
	out := do("box-c", "ls")
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("ls took %s", took)
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 5 || !strings.Contains(lines[1], "up") || !strings.Contains(lines[2], "up") || !strings.Contains(lines[3], "off") || !strings.Contains(lines[3], "it did not answer in time") {
		t.Fatalf("%s", out)
	}
	var rows []row
	if err := json.Unmarshal([]byte(do("box-c", "ls", "--json")), &rows); err != nil || len(rows) != 3 || rows[2].State != StateOff || rows[2].Seen.IsZero() {
		t.Fatalf("%+v, %v", rows, err)
	}
	do("second is up (ssh box-b), and knows you as full", "check", "sec")
	do("second is now called box-b", "rename", "second", "box-b")
	do("is the beginning of several hosts: box-a, box-c, box-b"[:43], "check", "box")
	do("forgot box-a (ssh box-a)", "rm", "box-a")
	do("no saved host is \"box-a\"", "check", "box-a")
	for _, bad := range [][]string{{"add"}, {"add", "a", "b"}, {"rm"}, {"rename", "x"}, {"nonsense"}, {"ls", "x"}, {"add", "--at", "x", "y"}, {"rm", "--force", "x"}} {
		do("usage: fleetctl hosts", bad...)
	}
	ran, _ := os.ReadFile(calls)
	raw, _ := os.ReadFile(b.path())
	for what, s := range map[string]string{"what was printed": all.String(), "ssh's command lines": string(ran), "hosts.json": string(raw)} {
		if strings.Contains(s, "made-up-token") {
			t.Errorf("%s has a token", what)
		}
	}
	for n, x := range boxes {
		for m := range boxes {
			if n != m && x.saw("made-up-token-"+m[4:]) {
				t.Errorf("%s got the token of %s", n, m)
			}
		}
	}
}
