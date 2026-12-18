package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeConversationClaude is a fake CLI that appends each spawn's arguments
// and KARMAX_HARNESS_SESSION to spawns, each message it is sent to inbox, and
// that dies the way the real CLI does when told to resume a transcript that
// does not exist (any --resume of an id in missing).
func writeConversationClaude(t *testing.T, missing string) (bin, spawns, inbox string) {
	t.Helper()
	dir := t.TempDir()
	spawns, inbox = filepath.Join(dir, "spawns"), filepath.Join(dir, "inbox")
	bin = filepath.Join(dir, "fakeclaude.sh")
	body := "#!/bin/bash\n" +
		"echo \"$KARMAX_HARNESS_SESSION $*\" >> " + spawns + "\n" +
		"if [ -n \"" + missing + "\" ] && [[ \"$*\" == *\"--resume " + missing + "\"* ]]; then\n" +
		"  echo \"No conversation found with session ID: " + missing + "\" >&2; exit 1\n" +
		"fi\n" +
		"while IFS= read -r line; do\n" +
		"  echo \"$line\" >> " + inbox + "\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"total_cost_usd\":0.001,\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\n" +
		"done\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, spawns, inbox
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	b, _ := os.ReadFile(path)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func convSupervisor(t *testing.T, bin string, st *memStore, cfg func(*Config)) *Supervisor {
	t.Helper()
	c := Config{
		Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 8,
		Policies: map[string]Policy{"agent": {Idle: 30 * time.Minute, TurnTimeout: 5 * time.Second}},
		Env:      os.Environ(),
	}
	if cfg != nil {
		cfg(&c)
	}
	sup := New(c, st, NewBreaker(0.95, nil), testLog{t}, nil)
	t.Cleanup(sup.Shutdown)
	return sup
}

// A conversation's session closed for being idle (or by a restart) is
// resumed by its next message, so the conversation's history is back; and
// the process knows its own key.
func TestAClosedConversationIsResumedByItsNextMessage(t *testing.T) {
	bin, spawns, _ := writeConversationClaude(t, "")
	st := newMemStore()
	sup := convSupervisor(t, bin, st, nil)
	const key = "agent:a:conv:gchat:x/spaces/DM1"
	if _, err := sup.Send(context.Background(), key, "agent", "hello"); err != nil {
		t.Fatal(err)
	}
	rec, _ := st.GetHarnessSession(key)
	sup.Close(key)
	if _, err := sup.Send(context.Background(), key, "agent", "again"); err != nil {
		t.Fatal(err)
	}
	got := lines(t, spawns)
	if len(got) != 2 {
		t.Fatalf("spawns %q", got)
	}
	if !strings.HasPrefix(got[0], key+" ") || !strings.Contains(got[0], "--session-id "+rec.HarnessSessionID) {
		t.Errorf("first spawn %q", got[0])
	}
	if !strings.Contains(got[1], "--resume "+rec.HarnessSessionID) {
		t.Errorf("the closed conversation was not resumed: %q", got[1])
	}
}

// A transcript that is gone cannot be resumed: the CLI dies saying so. The
// message is not lost: the conversation starts over once, under a new id,
// with the caller's recap before the message.
func TestAMissingTranscriptStartsOverWithARecap(t *testing.T) {
	const gone = "11111111-2222-3333-4444-555555555555"
	bin, spawns, inbox := writeConversationClaude(t, gone)
	st := newMemStore()
	const key = "agent:a:conv:gmail:x/t1"
	now := time.Now()
	_ = st.SaveHarnessSession(SessionRecord{Key: key, HarnessSessionID: gone, Kind: "agent",
		State: HarnessClosed, StartedAt: now, LastActivityAt: now, Turns: 7})
	sup := convSupervisor(t, bin, st, nil)
	asked := 0
	turn, err := sup.SendWith(context.Background(), key, "agent", "what did I ask you?", Options{
		OnFresh: func() string { asked++; return "RECAP: they asked about the lease" },
	})
	if err != nil || turn.Text != "ok" {
		t.Fatalf("turn %+v err %v", turn, err)
	}
	got := lines(t, spawns)
	if len(got) != 2 || !strings.Contains(got[0], "--resume "+gone) || strings.Contains(got[1], gone) {
		t.Fatalf("spawns %q: want a failed resume, then a fresh session under a new id", got)
	}
	msgs := lines(t, inbox)
	if asked != 1 || len(msgs) != 1 || !strings.Contains(msgs[0], "RECAP: they asked about the lease") ||
		!strings.Contains(msgs[0], "what did I ask you?") {
		t.Fatalf("recap asked %d times; messages %q", asked, msgs)
	}
	// The recap is for the first turn only: the session has it now.
	if _, err := sup.SendWith(context.Background(), key, "agent", "thanks", Options{
		OnFresh: func() string { asked++; return "RECAP again" },
	}); err != nil {
		t.Fatal(err)
	}
	if asked != 1 || strings.Contains(strings.Join(lines(t, inbox), ""), "RECAP again") {
		t.Fatal("the recap was sent again on a session that already has it")
	}
	if rec, _ := st.GetHarnessSession(key); rec == nil || rec.HarnessSessionID == gone {
		t.Fatalf("the record still names the gone transcript: %+v", rec)
	}
}

// A session resumed normally gets no recap: its transcript is the history.
func TestAResumedConversationGetsNoRecap(t *testing.T) {
	bin, _, inbox := writeConversationClaude(t, "")
	st := newMemStore()
	const key = "agent:a:conv:x:1"
	now := time.Now()
	_ = st.SaveHarnessSession(SessionRecord{Key: key, HarnessSessionID: "7d038337-e2a5-4008-a8f5-1eca783d6d5d",
		Kind: "agent", State: HarnessDead, StartedAt: now, LastActivityAt: now, Turns: 3})
	sup := convSupervisor(t, bin, st, nil)
	if _, err := sup.SendWith(context.Background(), key, "agent", "hi", Options{
		OnFresh: func() string { return "RECAP" },
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(lines(t, inbox), ""), "RECAP") {
		t.Fatal("a resumed session was sent a recap")
	}
}

// MakeRoom closes the least recently used idle session of the group, not
// one outside it and not the one making room.
func TestMakeRoomClosesTheLeastRecentlyUsedOfItsGroup(t *testing.T) {
	bin, _, _ := writeConversationClaude(t, "")
	st := newMemStore()
	sup := convSupervisor(t, bin, st, nil)
	ctx := context.Background()
	conv := func(k string) bool { return strings.Contains(k, ":conv:") }
	for _, k := range []string{"agent:a:conv:x:old", "agent:a", "agent:a:conv:x:mid", "agent:a:conv:x:new"} {
		if _, err := sup.Send(ctx, k, "agent", "hi"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Millisecond) // distinct LastActivityAt
	}
	if n := sup.MakeRoom(conv, 3, "agent:a:conv:x:next"); n != 1 {
		t.Fatalf("closed %d, want 1", n)
	}
	live := strings.Join(sup.Live(), ",")
	if strings.Contains(live, ":old") || !strings.Contains(live, "agent:a,") || !strings.Contains(live, ":mid") {
		t.Fatalf("live after making room: %s", live)
	}
	if rec, _ := st.GetHarnessSession("agent:a:conv:x:old"); rec == nil || rec.State != HarnessClosed || rec.Turns == 0 {
		t.Fatalf("the evicted conversation is not left resumable: %+v", rec)
	}
	if n := sup.MakeRoom(conv, 3, ""); n != 0 {
		t.Fatalf("closed %d below the cap", n)
	}
}

// KeyIdle gives a group of keys its own idle window within one kind.
func TestKeyIdleOverridesTheKindsWindow(t *testing.T) {
	bin, _, _ := writeConversationClaude(t, "")
	st := newMemStore()
	sup := convSupervisor(t, bin, st, func(c *Config) {
		c.KeyIdle = map[string]time.Duration{"agent:a:conv:": time.Minute}
	})
	ctx := context.Background()
	for _, k := range []string{"agent:a", "agent:a:conv:x:1"} {
		if _, err := sup.Send(ctx, k, "agent", "hi"); err != nil {
			t.Fatal(err)
		}
	}
	sup.Reap(time.Now().Add(5 * time.Minute))
	if live := strings.Join(sup.Live(), ","); live != "agent:a" {
		t.Fatalf("live after 5 idle minutes: %q (the conversation's 1m window, the kind's 30m)", live)
	}
}
