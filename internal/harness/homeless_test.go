package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeCLI records its argv and cwd per spawn, refuses any --resume with the
// CLI's missing-conversation words when refuseResume is set, and otherwise
// answers every turn.
func fakeCLI(t *testing.T, refuseResume bool) (bin, logFile string) {
	t.Helper()
	dir := t.TempDir()
	logFile = filepath.Join(dir, "spawns")
	refuse := ""
	if refuseResume {
		refuse = "case \" $* \" in *\" --resume \"*) echo \"No conversation found with session ID: x\" >&2; exit 1;; esac\n"
	}
	body := "#!/bin/bash\n" +
		"echo \"$(pwd)|$*\" >> " + logFile + "\n" +
		refuse +
		"while IFS= read -r line; do\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"total_cost_usd\":0.001,\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\n" +
		"done\n"
	bin = filepath.Join(dir, "fakeclaude.sh")
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, logFile
}

type spawnRec struct{ cwd, args string }

func spawns(t *testing.T, logFile string) []spawnRec {
	t.Helper()
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("no spawn was recorded: %v", err)
	}
	var out []spawnRec
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		cwd, args, _ := strings.Cut(l, "|")
		out = append(out, spawnRec{cwd, args})
	}
	return out
}

func homelessSupervisor(t *testing.T, bin string, st *memStore, home string, mut func(*Config)) *Supervisor {
	t.Helper()
	cfg := Config{
		Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 8,
		Policies: map[string]Policy{
			"chat":    {Idle: time.Minute, TurnTimeout: 5 * time.Second},
			"oneshot": {Idle: time.Minute, TurnTimeout: 5 * time.Second, Ephemeral: true},
		},
		Env: append(os.Environ(), "HOME="+home),
	}
	if mut != nil {
		mut(&cfg)
	}
	sup := New(cfg, st, NewBreaker(0.95, nil), testLog{t}, nil)
	t.Cleanup(sup.Shutdown)
	return sup
}

func TestASessionAskedToRunInHomeRunsInItsKindsDir(t *testing.T) {
	bin, log := fakeCLI(t, false)
	home := t.TempDir()
	sup := homelessSupervisor(t, bin, newMemStore(), home, nil)

	if _, err := sup.SendWith(context.Background(), "chat:1", "chat", "hi", Options{Workdir: home}); err != nil {
		t.Fatal(err)
	}
	got := spawns(t, log)[0].cwd
	if got == home {
		t.Fatalf("the CLI ran in the operator's home %s", home)
	}
	if want := filepath.Join(sup.cfg.WorkdirRoot, "chat"); got != want {
		t.Fatalf("cwd = %s, want the kind's dir %s", got, want)
	}
}

func TestAnEphemeralKindWritesNoTranscriptAndNeverResumes(t *testing.T) {
	bin, log := fakeCLI(t, false)
	st := newMemStore()
	st.rows["once"] = &SessionRecord{Key: "once", HarnessSessionID: "11111111-1111-1111-1111-111111111111",
		Kind: "oneshot", State: HarnessDead, Turns: 2}
	sup := homelessSupervisor(t, bin, st, t.TempDir(), nil)

	if _, err := sup.SendWith(context.Background(), "once", "oneshot", "hi", Options{}); err != nil {
		t.Fatal(err)
	}
	args := spawns(t, log)[0].args
	if !strings.Contains(args, "--no-session-persistence") {
		t.Fatalf("an ephemeral session must not persist its transcript: %s", args)
	}
	if strings.Contains(args, "--resume") {
		t.Fatalf("an ephemeral session must never resume: %s", args)
	}
}

func TestADurableKindKeepsItsTranscript(t *testing.T) {
	bin, log := fakeCLI(t, false)
	sup := homelessSupervisor(t, bin, newMemStore(), t.TempDir(), nil)
	if _, err := sup.SendWith(context.Background(), "chat:2", "chat", "hi", Options{}); err != nil {
		t.Fatal(err)
	}
	if args := spawns(t, log)[0].args; strings.Contains(args, "--no-session-persistence") {
		t.Fatalf("a resumable session lost its transcript: %s", args)
	}
}

// The 214-a-day broken pipe: a row naming a conversation the CLI has since
// cleaned up was resumed on every turn, and every turn died.
func TestAConversationTheCLINoLongerHasStartsOverInTheSameCall(t *testing.T) {
	bin, log := fakeCLI(t, true)
	const old = "22222222-2222-2222-2222-222222222222"
	st := newMemStore()
	st.rows["api/summary"] = &SessionRecord{Key: "api/summary", HarnessSessionID: old, Kind: "chat",
		State: HarnessDead, Turns: 5}
	sup := homelessSupervisor(t, bin, st, t.TempDir(), nil)

	turn, err := sup.SendWith(context.Background(), "api/summary", "chat", "summarise", Options{})
	if err != nil {
		t.Fatalf("the turn failed instead of starting over: %v", err)
	}
	if turn.Text != "ok" {
		t.Fatalf("text = %q", turn.Text)
	}
	rec, _ := st.GetHarnessSession("api/summary")
	if rec == nil || rec.HarnessSessionID == old {
		t.Fatalf("the row still names the gone conversation: %+v", rec)
	}
	if n := len(spawns(t, log)); n != 2 {
		t.Fatalf("spawns = %d, want the failed resume and one fresh start", n)
	}
	if _, err := sup.SendWith(context.Background(), "api/summary", "chat", "again", Options{}); err != nil {
		t.Fatalf("the next turn failed: %v", err)
	}
}
