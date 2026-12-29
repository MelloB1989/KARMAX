package harness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// The same inputs with KARMAX_PEOPLE off, here and on integration-next6
// (1c68709d): testdata/offbase.txt is what this file wrote there with
// OFFBASE_WRITE=1.
func TestSwitchOffIsAsTheBase(t *testing.T) {
	got := offBaseDump(t)
	if os.Getenv("OFFBASE_WRITE") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("testdata/offbase.txt", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile("testdata/offbase.txt")
	if err != nil {
		t.Fatal(err)
	}
	was, now := strings.Split(string(raw), "\n"), strings.Split(got, "\n")
	for i := range max(len(was), len(now)) {
		var w, n string
		if i < len(was) {
			w = was[i]
		}
		if i < len(now) {
			n = now[i]
		}
		if w != n {
			t.Errorf("line %d\nbefore: %s\nnow:    %s", i+1, w, n)
		}
	}
}

// withoutLineID is the id of a written line, which the base did not send.
var withoutLineID = regexp.MustCompile(`,"uuid":"[0-9a-f-]{36}"`)

// offBaseDump is how sessions start, resume and are kept: the arguments and what
// is on their input, over two starts of KARMAX.
func offBaseDump(t *testing.T) string {
	var out strings.Builder
	{
		dir := t.TempDir()
		seen := filepath.Join(dir, "seen")
		bin := writeScript(t, "printf 'start\\n' >> "+seen+"\nprintf 'arg %s\\n' \"$@\" >> "+seen+"\n"+
			"while IFS= read -r line; do printf 'in %s\\n' \"$line\" >> "+seen+"; "+resultLine+"done\n")
		mem := newMemStore()
		cfg := Config{Binary: bin, WorkdirRoot: filepath.Join(dir, "w"), MaxLive: 4, Env: os.Environ()}
		opt := Options{SystemPrompt: "be brief", MCPConfig: `{"mcpServers":{}}`}
		for round := range 2 {
			sup := New(cfg, mem, NewBreaker(0.95, nil), testLog{t}, nil)
			for _, key := range []string{"agent:nexus", "agent:nexus", "chat:1"} {
				ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
				turn, err := sup.SendWith(ctx, key, "orchestrator", fmt.Sprintf("hi %d", round), opt)
				stop()
				fmt.Fprintf(&out, "%s: %q %v\n", key, turn.Text, err)
			}
			sup.Shutdown()
		}
		raw, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(raw)
		keys := []string{}
		for k, r := range mem.rows {
			keys = append(keys, fmt.Sprintf("row %s %s %s %s %s %d %q\n", k, r.HarnessSessionID, r.Kind, r.Model, r.State, r.Turns, r.LastError))
		}
		sort.Strings(keys)
		out.WriteString(strings.Join(keys, ""))
	}
	ids := map[string]string{}
	return regexp.MustCompile(`/tmp/[^\s"]*|[0-9a-f]{8}-[0-9a-f-]{27}`).ReplaceAllStringFunc(withoutLineID.ReplaceAllString(out.String(), ""), func(s string) string {
		if strings.HasPrefix(s, "/") {
			return "~"
		}
		if ids[s] == "" {
			ids[s] = fmt.Sprintf("id%d", len(ids)+1)
		}
		return ids[s]
	})
}
