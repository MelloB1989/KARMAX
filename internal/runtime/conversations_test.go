package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// convClaude is a fake CLI: it logs "<session key> <args>" per spawn and
// each message it is sent, answers every message, and refuses to resume any
// session id listed in the file gone (the real CLI's "No conversation found").
type convClaude struct{ bin, spawns, inbox, gone string }

func newConvClaude(t *testing.T) convClaude {
	t.Helper()
	dir := t.TempDir()
	c := convClaude{bin: filepath.Join(dir, "claude.sh"), spawns: filepath.Join(dir, "spawns"),
		inbox: filepath.Join(dir, "inbox"), gone: filepath.Join(dir, "gone")}
	body := "#!/bin/bash\n" +
		"echo \"$KARMAX_HARNESS_SESSION $*\" >> " + c.spawns + "\n" +
		"if [ -f " + c.gone + " ]; then while read -r id; do\n" +
		"  if [[ \"$*\" == *\"--resume $id\"* ]]; then echo \"No conversation found with session ID: $id\" >&2; exit 1; fi\n" +
		"done < " + c.gone + "; fi\n" +
		"while IFS= read -r line; do\n" +
		"  echo \"$line\" >> " + c.inbox + "\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"noted\",\"total_cost_usd\":0.001,\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\n" +
		"done\n"
	if err := os.WriteFile(c.bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c convClaude) spawnLines(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(c.spawns)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func convDB(t *testing.T, path string) *store.Store {
	t.Helper()
	db, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func convSup(t *testing.T, c convClaude, db *store.Store, root string) *harness.Supervisor {
	t.Helper()
	sup := harness.New(harness.Config{
		Binary: c.bin, WorkdirRoot: root, MaxLive: 8,
		Policies: map[string]harness.Policy{"agent": {Idle: 30 * time.Minute, TurnTimeout: 5 * time.Second}},
		Env:      os.Environ(),
	}, harnessStore{db}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
	t.Cleanup(sup.Shutdown)
	return sup
}

// turnIn runs one agent turn for conversation conv through the real brain,
// sender and supervisor.
func turnIn(t *testing.T, b agent.Brain, conv, msg string) {
	t.Helper()
	ctx := agent.WithConversationKey(context.Background(), conv)
	if _, _, err := b.ProcessMessageWithheld(ctx, msg, nil, nil); err != nil {
		t.Fatalf("turn %q in %q: %v", msg, conv, err)
	}
}

func liveConversations(sup *harness.Supervisor) []string {
	var out []string
	for _, k := range sup.Live() {
		if isConversationKey(k) {
			out = append(out, k)
		}
	}
	return out
}

// Two chats get two sessions; the same chat keeps its one; a turn for no
// conversation uses the agent's own. Every conversation session runs in the
// agent's directory, with the agent's prompt.
func TestEachConversationGetsItsOwnSession(t *testing.T) {
	c := newConvClaude(t)
	db := convDB(t, filepath.Join(t.TempDir(), "k.db"))
	sup := convSup(t, c, db, t.TempDir())
	conv := newConversationSessions(sup, 4, db)
	send := harnessSenderFor{sup: sup, prompts: map[string]string{"agent:a": "BRIEF"}, conv: conv}
	b := agent.NewHarnessBrain(send, "agent:a", "agent", nil)

	turnIn(t, b, "conv:gchat:x/spaces/A", "hi from A")
	turnIn(t, b, "conv:gchat:x/spaces/B", "hi from B")
	turnIn(t, b, "conv:gchat:x/spaces/A", "A again")
	turnIn(t, b, "", "scheduled job")

	spawns := c.spawnLines(t)
	if len(spawns) != 3 {
		t.Fatalf("spawns %q: want one per conversation plus the agent's own", spawns)
	}
	for i, k := range []string{"agent:a:conv:gchat:x/spaces/A", "agent:a:conv:gchat:x/spaces/B", "agent:a"} {
		if !strings.HasPrefix(spawns[i], k+" ") || !strings.Contains(spawns[i], "BRIEF") {
			t.Errorf("spawn %d = %q, want session %q with the agent's prompt", i, spawns[i], k)
		}
	}
	for _, k := range []string{"agent:a:conv:gchat:x/spaces/A", "agent:a:conv:gchat:x/spaces/B"} {
		rec, _ := db.GetHarnessSession(k)
		if rec == nil || rec.Workdir != sup.WorkdirFor("agent:a") {
			t.Errorf("%s runs in %+v, want the agent's directory", k, rec)
		}
	}
	if got := conv.count(); got != 2 {
		t.Errorf("conversations running = %d, want 2", got)
	}
}

// With conversations off, every turn shares the agent's one session.
func TestConversationsOffShareTheAgentsSession(t *testing.T) {
	c := newConvClaude(t)
	db := convDB(t, filepath.Join(t.TempDir(), "k.db"))
	sup := convSup(t, c, db, t.TempDir())
	b := agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{}}, "agent:a", "agent", nil)
	turnIn(t, b, "conv:gchat:x/spaces/A", "1")
	turnIn(t, b, "conv:gchat:x/spaces/B", "2")
	if live := strings.Join(sup.Live(), ","); live != "agent:a" {
		t.Fatalf("live %q, want only the agent's session", live)
	}
}

// At the cap, a new conversation closes the least recently used idle one;
// that one's next message resumes it, history and all.
func TestTheCapClosesTheLeastRecentlyUsedAndItResumes(t *testing.T) {
	c := newConvClaude(t)
	db := convDB(t, filepath.Join(t.TempDir(), "k.db"))
	sup := convSup(t, c, db, t.TempDir())
	b := agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{},
		conv: newConversationSessions(sup, 2, db)}, "agent:a", "agent", nil)

	for _, conv := range []string{"conv:x:1", "conv:x:2", "conv:x:3"} {
		turnIn(t, b, conv, "hello")
		time.Sleep(20 * time.Millisecond)
	}
	if live := strings.Join(liveConversations(sup), ","); live != "agent:a:conv:x:2,agent:a:conv:x:3" {
		t.Fatalf("live conversations %q, want the two most recent", live)
	}
	first, _ := db.GetHarnessSession("agent:a:conv:x:1")
	turnIn(t, b, "conv:x:1", "back again")
	spawns := c.spawnLines(t)
	last := spawns[len(spawns)-1]
	if !strings.HasPrefix(last, "agent:a:conv:x:1 ") || !strings.Contains(last, "--resume "+first.HarnessSessionID) {
		t.Fatalf("the evicted conversation was not resumed: %q", last)
	}
	if n := len(liveConversations(sup)); n != 2 {
		t.Fatalf("%d conversations running, want the cap of 2", n)
	}
}

// The conversation → session mapping is the harness_sessions table: a new
// daemon (new supervisor, same database) resumes each conversation's own
// transcript on its next message.
func TestAConversationResumesAfterARestart(t *testing.T) {
	c := newConvClaude(t)
	dbPath, root := filepath.Join(t.TempDir(), "k.db"), t.TempDir()
	db := convDB(t, dbPath)
	sup := convSup(t, c, db, root)
	b := agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{},
		conv: newConversationSessions(sup, 4, db)}, "agent:a", "agent", nil)
	turnIn(t, b, "conv:gmail:me/t1", "first")
	turnIn(t, b, "conv:gmail:me/t2", "other")
	before, _ := db.GetHarnessSession("agent:a:conv:gmail:me/t1")
	sup.Shutdown()

	sup2 := convSup(t, c, db, root)
	sup2.ReapOrphans()
	b2 := agent.NewHarnessBrain(harnessSenderFor{sup: sup2, prompts: map[string]string{},
		conv: newConversationSessions(sup2, 4, db)}, "agent:a", "agent", nil)
	turnIn(t, b2, "conv:gmail:me/t1", "after the restart")
	spawns := c.spawnLines(t)
	if last := spawns[len(spawns)-1]; !strings.Contains(last, "--resume "+before.HarnessSessionID) {
		t.Fatalf("after a restart the conversation started over: %q", last)
	}
}

// A conversation whose transcript is gone starts over with a recap of its
// last exchanges, so the agent does not meet the person as a stranger.
func TestALostTranscriptIsReplacedByARecap(t *testing.T) {
	c := newConvClaude(t)
	db := convDB(t, filepath.Join(t.TempDir(), "k.db"))
	sup := convSup(t, c, db, t.TempDir())
	b := agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{},
		conv: newConversationSessions(sup, 4, db)}, "agent:a", "agent", nil)
	turnIn(t, b, "conv:gchat:x/dm", "my name is Dana and I need the lease by Friday")
	turnIn(t, b, "conv:gchat:x/dm", "also cc Priya")
	rec, _ := db.GetHarnessSession("agent:a:conv:gchat:x/dm")
	sup.Close("agent:a:conv:gchat:x/dm")
	if err := os.WriteFile(c.gone, []byte(rec.HarnessSessionID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	turnIn(t, b, "conv:gchat:x/dm", "any update?")
	inbox, _ := os.ReadFile(c.inbox)
	msgs := strings.Split(strings.TrimSpace(string(inbox)), "\n")
	last := msgs[len(msgs)-1]
	for _, want := range []string{"RECAP OF THIS CONVERSATION", "my name is Dana", "also cc Priya", "noted", "any update?"} {
		if !strings.Contains(last, want) {
			t.Errorf("the fresh session's first message lacks %q: %s", want, last)
		}
	}
	if now, _ := db.GetHarnessSession("agent:a:conv:gchat:x/dm"); now.HarnessSessionID == rec.HarnessSessionID {
		t.Error("the conversation still names the transcript that is gone")
	}
}

// Conversation turns in flight are capped; one that cannot get a slot
// before its deadline is not sent (and so is parked or retried, not failed).
func TestAConversationTurnWaitsForASlot(t *testing.T) {
	c := newConvClaude(t)
	db := convDB(t, filepath.Join(t.TempDir(), "k.db"))
	sup := convSup(t, c, db, t.TempDir())
	conv := newConversationSessions(sup, 1, db)
	release, err := conv.acquire(context.Background(), "agent:a:conv:x:busy")
	if err != nil {
		t.Fatal(err)
	}
	send := harnessSenderFor{sup: sup, prompts: map[string]string{}, conv: conv}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	turn, err := send.Send(ctx, "agent:a:conv:x:waiting", "agent", "hi")
	if !errors.Is(err, harness.ErrTurnNotSent) || turn.Available || harnessOutage(err) {
		t.Fatalf("want a turn not sent (not an outage), got %+v %v", turn, err)
	}
	release()
	if _, err := send.Send(context.Background(), "agent:a:conv:x:waiting", "agent", "hi"); err != nil {
		t.Fatalf("with a slot free: %v", err)
	}
}

// A background turn on a conversation's session belongs to its agent.
func TestAConversationSessionBelongsToItsAgent(t *testing.T) {
	for key, want := range map[string]string{
		"agent:main":                       "main",
		"agent:main:conv:gchat:x/spaces/A": "main",
		"gchat-memory":                     "gchat-memory",
	} {
		if got := agentOfSession(key); got != want {
			t.Errorf("agentOfSession(%q) = %q, want %q", key, got, want)
		}
	}
	cfg := &config.KarmaxConfig{}
	cfg.Agents = []config.AgentDefConfig{{ID: "main"}}
	cfg.Harness.Conversations.Idle = "45m"
	if got := conversationIdle(cfg)["agent:main:conv:"]; got != 45*time.Minute {
		t.Errorf("idle for main's conversations = %s", got)
	}
	off := false
	cfg.Harness.Conversations.Enabled = &off
	if conversationIdle(cfg) != nil {
		t.Error("idle windows set with conversations off")
	}
}
