package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Real processes, killed with SIGKILL at random moments while they take in
// and answer three quick messages, with lanes on or off as the test process
// has them. Each run is killed twice: once anywhere in its work, and once
// again while the process after it takes that work up. A third process then
// finishes it.
//
// A message is accepted once the router has handed it to the agent; a mark
// of that is on disk, synced, before anything else happens. A process after a
// kill is handed again only what the killed one had not accepted, as the bus
// does: an accepted message is answered from what is on disk alone.
//
// Every message is answered, in order. None is answered twice, unless the
// answer before went out and the process died before anything recorded it
// (counted, and told apart), or, without lanes, it was given in the same second
// as the one before.
//
// KARMAX_KILLS is how many runs to make (default 32).

var killWords = []string{"alpha", "bravo", "charlie"}

// killTurn is how long a kill session's turn takes.
var killTurn = 15 * time.Millisecond

const killChat = "op"

// killSender is a session that answers what it is asked about, in a few
// milliseconds: no model is called.
type killSender struct{}

func (killSender) Send(ctx context.Context, _, _, text string) (agent.HarnessTurn, error) {
	select {
	case <-time.After(killTurn):
	case <-ctx.Done():
		return agent.HarnessTurn{}, ctx.Err()
	}
	// It answers its task alone: what earlier turns left open (beforeNote) is
	// for a model to weigh, and this one cannot.
	if from := strings.Index(text, "## Current Task"); from >= 0 {
		text = text[from:]
	}
	// What came after the turn's own events is not what it answers.
	if from := strings.Index(text, "## What came after"); from >= 0 {
		rest := text[from+3:]
		end := strings.Index(rest, "\n## ")
		if end < 0 {
			end = len(rest) - 1
		}
		text = text[:from] + rest[end+1:]
	}
	var said []string
	for _, w := range killWords {
		if strings.Contains(text, w) {
			said = append(said, w)
		}
	}
	return agent.HarnessTurn{Available: true, Text: "about " + strings.Join(said, " and ")}, nil
}

// appendSynced writes one line to the end of a file, and to the disk.
func appendSynced(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		return err
	}
	return f.Sync()
}

// readLines is a file's lines; none if it is not there.
func readLines(path string) []string {
	raw, _ := os.ReadFile(path)
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// TestKilledDaemon is the process that is killed, or started after it.
func TestKilledDaemon(t *testing.T) {
	dir := os.Getenv("KARMAX_KILL_DIR")
	if dir == "" {
		t.Skip("run by TestAProcessKilledTwiceAtRandomMomentsLosesNothing")
	}
	if words := os.Getenv("KARMAX_KILL_WORDS"); words != "" {
		withKillWords(t, strings.Split(words, ","))
	}
	if d, err := time.ParseDuration(os.Getenv("KARMAX_KILL_TURN")); err == nil {
		killTurn = d
	}
	raw, err := os.ReadFile(filepath.Join(dir, "events.json"))
	if err != nil {
		t.Fatal(err)
	}
	var evs []bus.Event
	if err := json.Unmarshal(raw, &evs); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"KARMAX_LOOPS_DIR", "KARMAX_RECIPES_DIR", "KARMAX_DATA_DIR"} {
		t.Setenv(d, t.TempDir())
	}
	log := zap.NewNop()
	if os.Getenv("KARMAX_KILL_LOG") != "" {
		cfg := zap.NewDevelopmentConfig()
		cfg.OutputPaths = []string{filepath.Join(dir, fmt.Sprintf("log-%d", os.Getpid()))}
		log, _ = cfg.Build()
	}
	s, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rt := &KarmaxRuntime{store: s, log: log, cfg: &config.KarmaxConfig{},
		memory: memory.NewFactory(t.TempDir(), s, zap.NewNop()), pending: newPendingTriggers(),
		loopDefaultAgent: "a", bus: bus.NewLog(s, "", zap.NewNop())}
	rt.agents = agent.NewRegistry(rt.bus, s, log)
	a, err := rt.agents.Register(agent.AgentDef{ID: "a"}, memory.NewManager("a", "a", filepath.Join(dir, "memory"), s, zap.NewNop()), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats([]string{killChat})
	n := 0
	a.SetCommsSend(func(_, target, content string) error {
		// It has gone out once it is on disk; the record of it comes after.
		n++
		id := fmt.Sprintf("out-%d-%d", os.Getpid(), n)
		line, _ := json.Marshal([]string{id, target + ": " + content})
		if err := appendSynced(filepath.Join(dir, "sent"), string(line)); err != nil {
			return err
		}
		return s.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: target,
			ChannelType: "whatsapp", Direction: "outbound", Content: content})
	})
	a.SetHarnessBrain(agent.NewHarnessBrain(killSender{}, "agent:a", "agent", nil))
	// Killed that long after it starts, or after it has handed on what it took
	// up (KARMAX_KILL_FROM=resume).
	killLater := func() {
		if ms, err := strconv.Atoi(os.Getenv("KARMAX_KILL_AFTER")); err == nil {
			time.AfterFunc(time.Duration(ms)*time.Millisecond, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) })
		}
	}
	fromResume := os.Getenv("KARMAX_KILL_FROM") == "resume"
	if !fromResume {
		killLater()
	}
	began := time.Now()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	// As the daemon starts: its agents, then what it was killed in the middle of.
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	rt.resumeInterruptedTurns()
	var held int
	_ = s.DB().QueryRow(`SELECT COUNT(*) FROM agent_turns WHERE status IN ('interrupted', 'running')`).Scan(&held)
	_ = appendSynced(filepath.Join(dir, "held"), strconv.Itoa(held))
	if fromResume {
		killLater()
	}
	accepted := map[string]bool{}
	for _, id := range readLines(filepath.Join(dir, "accepted")) {
		accepted[id] = true
	}
	// As the router does (giveToAgent) with what the bus hands it: the journal
	// row, then the agent. The bus hands over again only what was not accepted.
	for _, e := range evs {
		if accepted[e.ID] {
			continue
		}
		// A refusal (a chat too far behind) is retried, as the bus does.
		for try := 1; ; try++ {
			err := rt.handTo(a, e)
			if err == nil {
				break
			}
			if try == 50 {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err := appendSynced(filepath.Join(dir, "accepted"), e.ID); err != nil {
			t.Fatal(err)
		}
		if len(evs) <= 3 {
			time.Sleep(time.Duration(rand.Intn(20)) * time.Millisecond)
		}
	}
	lanes, _ := agent.LaneConfigFromEnv()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the work was still open after 30 s")
		}
		done := 0
		for _, e := range evs {
			var status string
			q := `SELECT status FROM agent_turns WHERE event_id = ?`
			if lanes != nil {
				q = `SELECT status FROM lane_events WHERE event_id = ?`
			}
			if err := s.DB().QueryRow(q, e.ID).Scan(&status); err == nil && status != "open" && status != store.TurnRunning && status != store.TurnInterrupted {
				done++
			}
		}
		if done < len(evs) {
			continue
		}
		if lanes == nil {
			break
		}
		if open, batches, err := s.OpenLanes("a"); err == nil && len(open) == 0 && len(batches) == 0 {
			break
		}
	}
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "took"), []byte(strconv.FormatInt(time.Since(began).Milliseconds(), 10)), 0o600)
}

func TestAProcessKilledTwiceAtRandomMomentsLosesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("starts many processes")
	}
	runs := 32
	if n, err := strconv.Atoi(os.Getenv("KARMAX_KILLS")); err == nil && n > 0 {
		runs = n
	}
	t.Run("3 messages", func(t *testing.T) { killTwice(t, killWords, runs, killTurn, 1) })
	// More than a mailbox holds (32), with slow turns. One process has at most
	// 33 open (a chat too far behind is refused); the one after it takes up
	// those and is handed the rest, so a second kill soon after it starts
	// leaves the next start more cut turns of the chat than its mailbox takes.
	t.Run("45 messages", func(t *testing.T) { killTwice(t, killWordsN(45), max(runs/4, 4), 100*time.Millisecond, 2) })
}

// killTwice kills a process at a random moment of its work, then the one
// taking up after it in the first 1/soon of its; with soon above 1, counted
// from when it has handed on what it took up.
func killTwice(t *testing.T, words []string, runs int, turn time.Duration, soon int) {
	withKillWords(t, words)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The children have lanes as this process has them; on, they wait long
	// enough to bundle.
	coalesce := "0s"
	if cfg, _ := agent.LaneConfigFromEnv(); cfg != nil {
		coalesce = "150ms"
	}
	t.Logf("lanes in the children: KARMAX_COALESCE=%s", coalesce)
	daemon := func(dir string, env ...string) (killed bool, out []byte, err error) {
		c := exec.Command(self, "-test.run", "^TestKilledDaemon$", "-test.timeout", "60s")
		c.Env = append(append(os.Environ(), "KARMAX_KILL_DIR="+dir, "KARMAX_COALESCE="+coalesce,
			"KARMAX_KILL_WORDS="+strings.Join(killWords, ","), "KARMAX_KILL_TURN="+turn.String()), env...)
		out, err = c.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok && ee.Sys().(syscall.WaitStatus).Signaled() {
			return true, out, nil
		}
		return false, out, err
	}
	took := func(dir string) int {
		raw, _ := os.ReadFile(filepath.Join(dir, "took"))
		ms, _ := strconv.Atoi(string(raw))
		return ms
	}
	// The kills fall anywhere in the work: the first in that of an untouched
	// run, the second in that of a process taking up after a kill. Each span is
	// the middle one of five, so one slow start does not push most kills past
	// the end.
	middle := func(ms []int) int { sort.Ints(ms); return ms[len(ms)/2] }
	var spans, agains []int
	for range 5 {
		dir := t.TempDir()
		writeKillEvents(t, dir)
		if _, out, err := daemon(dir); err != nil {
			t.Fatalf("an untouched run failed: %v\n%s", err, out)
		}
		spans = append(spans, took(dir))
	}
	span := middle(spans)
	for range 5 {
		dir := t.TempDir()
		writeKillEvents(t, dir)
		_ = os.Remove(filepath.Join(dir, "took"))
		if _, out, err := daemon(dir, "KARMAX_KILL_AFTER="+strconv.Itoa(rand.Intn(span+1))); err != nil {
			t.Fatalf("a run killed once failed: %v\n%s", err, out)
		}
		if _, out, err := daemon(dir); err != nil {
			t.Fatalf("the process after a kill failed: %v\n%s", err, out)
		}
		agains = append(agains, took(dir))
	}
	again := middle(agains)
	t.Logf("an untouched run takes up to %d ms, one after a kill up to %d ms", span, again)

	mostHeld := 0
	var kills, twice, answers, lost, repeatedRecorded, repeatedInSecond, repeatedUnrecorded, unrecorded, outOfOrder, told int
	for i := range runs {
		dir := t.TempDir()
		writeKillEvents(t, dir)
		first, second := rand.Intn(span+1), rand.Intn(again/soon+1)
		at := fmt.Sprintf("killed after %d ms, then %d ms", first, second)
		_ = os.Remove(filepath.Join(dir, "held"))
		inRun := 0
		for k, ms := range []int{first, second} {
			env := []string{"KARMAX_KILL_AFTER=" + strconv.Itoa(ms)}
			if k == 1 && soon > 1 {
				env = append(env, "KARMAX_KILL_FROM=resume")
			}
			killed, out, err := daemon(dir, env...)
			if err != nil {
				t.Fatalf("run %d (%s): a process failed: %v\n%s", i, at, err, out)
			}
			if killed {
				kills++
				inRun++
			}
		}
		if inRun == 2 {
			twice++ // the second while the first was being taken up
		}
		if _, out, err := daemon(dir); err != nil {
			t.Fatalf("run %d (%s): the last process failed: %v\n%s", i, at, err, out)
		}
		for _, l := range readLines(filepath.Join(dir, "held")) {
			if n, _ := strconv.Atoi(l); n > mostHeld {
				mostHeld = n
			}
		}

		var sent, ids []string
		for _, line := range readLines(filepath.Join(dir, "sent")) {
			var l []string
			if json.Unmarshal([]byte(line), &l) == nil && len(l) == 2 {
				ids, sent = append(ids, l[0]), append(sent, l[1])
			}
		}
		s, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		recorded := map[string]time.Time{}
		rows, err := s.DB().Query(`SELECT id, created_at FROM channel_messages WHERE direction = 'outbound'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				t.Fatal(err)
			}
			recorded[id] = at
		}
		rows.Close()
		// Without lanes a restart tells whose answer one is by the second: one
		// in the second an earlier turn of the chat ended in is taken for that
		// turn's (turnAlreadySpoke), and the message is answered again rather
		// than never. Only a model as quick as this one answers two in a second.
		sameSecond := func(w, id string) bool {
			for _, e := range killWords[:slices.Index(killWords, w)] {
				var end time.Time
				if s.DB().QueryRow(`SELECT finished_at FROM agent_turns WHERE event_json LIKE '%about ' || ? || '%' AND finished_at IS NOT NULL`, e).Scan(&end) == nil &&
					coalesce == "0s" && !end.Truncate(time.Second).Before(recorded[id].Truncate(time.Second)) {
					return true
				}
			}
			return false
		}
		inSecond := map[string]bool{}
		for j, line := range sent {
			for _, w := range killWords {
				if strings.Contains(line, w) {
					inSecond[ids[j]] = inSecond[ids[j]] || sameSecond(w, ids[j])
				}
			}
		}
		notes, _ := s.ListNotifications(20)
		journal := dumpTables(s, "agent_turns", "lane_events", "turn_batches", "turn_sends")
		s.Close()
		answers += len(sent)

		// An answer that went out and was never recorded: the process died
		// between the two. What follows it may say the same again.
		unrec := map[int]bool{}
		for j, id := range ids {
			if recorded[id].IsZero() {
				unrec[j] = true
				unrecorded++
			}
		}
		firstAt := map[string]int{}
		for _, w := range killWords {
			lines := []int{}
			for j, line := range sent {
				if strings.Contains(line, w) {
					lines = append(lines, j)
				}
			}
			inApp := false
			for _, n := range notes {
				inApp = inApp || strings.Contains(n.Body, w)
			}
			switch {
			case len(lines) == 0 && inApp:
				told++ // whether its answer went cannot be known: said so in the app
				continue
			case len(lines) == 0:
				lost++
				t.Errorf("run %d (%s): %s was never answered: sent %q, notices %v\n%s\n%s", i, at, w, sent, noteBodies(notes), journal, killLogs(dir))
				continue
			}
			firstAt[w] = lines[0]
			// Each answer after the first must follow one that went out unrecorded.
			for k, j := range lines[1:] {
				if unrec[lines[k]] {
					repeatedUnrecorded++
				} else if inSecond[ids[lines[k]]] {
					repeatedInSecond++
				} else {
					repeatedRecorded++
					t.Errorf("run %d (%s): %s answered again though its answer was recorded: sent %q %q (line %d)\n%s\n%s", i, at, w, ids, sent, j, journal, killLogs(dir))
				}
			}
		}
		for k := 1; k < len(killWords); k++ {
			a, okA := firstAt[killWords[k-1]]
			b, okB := firstAt[killWords[k]]
			if okA && okB && a > b {
				outOfOrder++
				t.Errorf("run %d (%s): %s was answered before %s: %q", i, at, killWords[k], killWords[k-1], sent)
			}
		}
	}
	t.Logf("%d runs, %d kills, %d runs killed twice, %d answers sent, %d lost, %d said again though recorded, %d sent and not recorded, %d said again after one of those, %d said again for one second, %d out of order, %d told in the app as unsure; at most %d cut turns at one start",
		runs, kills, twice, answers, lost, repeatedRecorded, unrecorded, repeatedUnrecorded, repeatedInSecond, outOfOrder, told, mostHeld)
	if kills < runs || twice < runs/4 {
		t.Errorf("only %d kills, %d runs killed twice, in %d runs: the moments are too late", kills, twice, runs)
	}
}

// killLogs is what each process logged, when KARMAX_KILL_LOG asks for it.
func killLogs(dir string) string {
	var b strings.Builder
	logs, _ := filepath.Glob(filepath.Join(dir, "log-*"))
	for _, p := range logs {
		raw, _ := os.ReadFile(p)
		fmt.Fprintf(&b, "== %s\n%s", filepath.Base(p), raw)
	}
	return b.String()
}

// dumpTables is every row of those tables, for a failure to show.
func dumpTables(s *store.Store, tables ...string) string {
	var b strings.Builder
	for _, tb := range tables {
		rows, err := s.DB().Query(`SELECT * FROM ` + tb)
		if err != nil {
			continue
		}
		cols, _ := rows.Columns()
		fmt.Fprintf(&b, "%s %v\n", tb, cols)
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			_ = rows.Scan(ptrs...)
			for i, v := range vals {
				if raw, ok := v.([]byte); ok {
					vals[i] = string(raw)
				}
				if str, ok := vals[i].(string); ok && strings.HasPrefix(str, "{") {
					vals[i] = "{…}"
				}
			}
			fmt.Fprintf(&b, "  %v\n", vals)
		}
		rows.Close()
	}
	return b.String()
}

func noteBodies(notes []store.StoredNotification) []string {
	var out []string
	for _, n := range notes {
		out = append(out, n.Title+": "+n.Body)
	}
	return out
}

// writeKillEvents writes the three messages of a run, the same for each of its
// processes.
func writeKillEvents(t *testing.T, dir string) {
	t.Helper()
	var evs []bus.Event
	for i, w := range killWords {
		id := fmt.Sprintf("m%d", i+1)
		e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{
			"channel_id": killChat, "karmax_channel_id": "wa", "channel_type": "whatsapp", "sender_id": "p-" + killChat,
			"sender_name": "P", "content": "tell me about " + w, "message_id": id, "id": id, "audience": "dm",
		})
		e.ID = "ev-" + id
		evs = append(evs, e)
	}
	raw, _ := json.Marshal(evs)
	if err := os.WriteFile(filepath.Join(dir, "events.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
