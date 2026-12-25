package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Real processes, killed with SIGKILL at random moments while lanes (on) take
// in and answer a bundle of three quick messages. Each run is killed once and
// then started again until its work is done. Every message is answered, in
// order, and none twice, unless the answer before had gone out and the
// process died before anything recorded it (counted, and told apart).
//
// KARMAX_KILLS is how many runs to make (default 32).

var killWords = []string{"alpha", "bravo", "charlie"}

// killSender is a session that answers what it is asked about, in a few
// milliseconds: no model is called.
type killSender struct{}

func (killSender) Send(ctx context.Context, _, _, text string) (HarnessTurn, error) {
	select {
	case <-time.After(15 * time.Millisecond):
	case <-ctx.Done():
		return HarnessTurn{}, ctx.Err()
	}
	text = own(text)
	var said []string
	for _, w := range killWords {
		if strings.Contains(text, w) {
			said = append(said, w)
		}
	}
	return HarnessTurn{Available: true, Text: "about " + strings.Join(said, " and ")}, nil
}

// TestKilledChild is the process that is killed, or started after it.
func TestKilledChild(t *testing.T) {
	dir := os.Getenv("KARMAX_KILL_DIR")
	if dir == "" {
		t.Skip("run by TestAProcessKilledAtRandomMomentsAnswersEveryMessageOnceInOrder")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "events.json"))
	if err != nil {
		t.Fatal(err)
	}
	var evs []bus.Event
	if err := json.Unmarshal(raw, &evs); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out, err := os.OpenFile(filepath.Join(dir, "sent"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	a := NewAgent(AgentDef{ID: "a", Name: "A", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(s, "", zap.NewNop()), s,
		memory.NewManager("a", "a", t.TempDir(), s, zap.NewNop()), nil, nil, zap.NewNop())
	a.SetOperatorChats([]string{operatorChat})
	n := 0
	a.SetCommsSend(func(_, target, content string) error {
		// It has gone out once it is on disk; the record of it comes after.
		line, _ := json.Marshal(target + ": " + content)
		if _, err := out.Write(append(line, '\n')); err != nil {
			return err
		}
		if err := out.Sync(); err != nil {
			return err
		}
		n++
		return s.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprintf("out-%d-%d", os.Getpid(), n), ChannelID: target,
			ChannelType: "whatsapp", Direction: "outbound", Content: content})
	})
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	a.memoryModel, a.summaryModel = nil, nil
	a.SetHarnessBrain(NewHarnessBrain(killSender{}, "k", "agent", nil))
	// Killed that long after the first message comes in.
	if ms, err := strconv.Atoi(os.Getenv("KARMAX_KILL_AFTER")); err == nil {
		time.AfterFunc(time.Duration(ms)*time.Millisecond, func() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) })
	}
	began := time.Now()
	// As the router does, and as the bus hands over again after a restart
	// what it has no answer for: the journal row first, then the agent.
	for _, e := range evs {
		if _, err := s.StartAgentTurn(store.AgentTurn{ID: "turn-" + e.ID, AgentID: "a", EventID: e.ID, EventKind: string(e.Kind),
			EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if err := a.Send(e); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(rand.Intn(20)) * time.Millisecond)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the work was still open after 30 s")
		}
		done := 0
		for _, e := range evs {
			var status string
			if err := s.DB().QueryRow(`SELECT status FROM lane_events WHERE event_id = ?`, e.ID).Scan(&status); err == nil && status != "open" {
				done++
			}
		}
		if open, batches, err := s.OpenLanes("a"); err == nil && done == len(evs) && len(open) == 0 && len(batches) == 0 {
			break
		}
	}
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	a.laneSet().wait(5 * time.Second)
	_ = os.WriteFile(filepath.Join(dir, "took"), []byte(strconv.FormatInt(time.Since(began).Milliseconds(), 10)), 0o600)
}

func TestAProcessKilledAtRandomMomentsAnswersEveryMessageOnceInOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("starts many processes")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runs := 32
	if n, err := strconv.Atoi(os.Getenv("KARMAX_KILLS")); err == nil && n > 0 {
		runs = n
	}
	// The work of one run untouched, the longest of three: the kills fall
	// anywhere in it.
	span := 0
	for range 3 {
		dir := t.TempDir()
		writeKillEvents(t, dir)
		c := exec.Command(self, "-test.run", "^TestKilledChild$", "-test.timeout", "60s")
		c.Env = append(os.Environ(), "KARMAX_KILL_DIR="+dir, "KARMAX_COALESCE=150ms")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("an untouched run failed: %v\n%s", err, out)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, "took"))
		if ms, _ := strconv.Atoi(string(raw)); ms > span {
			span = ms
		}
	}
	t.Logf("an untouched run takes up to %d ms", span)
	var killed, answers, repeated, unrecorded, told int
	for i := range runs {
		dir := t.TempDir()
		writeKillEvents(t, dir)
		child := func(env ...string) ([]byte, error) {
			c := exec.Command(self, "-test.run", "^TestKilledChild$", "-test.timeout", "60s")
			c.Env = append(append(os.Environ(), "KARMAX_KILL_DIR="+dir, "KARMAX_COALESCE=150ms"), env...)
			return c.CombinedOutput()
		}
		after := rand.Intn(span + 1)
		out, err := child("KARMAX_KILL_AFTER=" + strconv.Itoa(after))
		if ee, ok := err.(*exec.ExitError); ok && ee.Sys().(syscall.WaitStatus).Signaled() {
			killed++
		} else if err != nil {
			t.Fatalf("run %d: the first process failed: %v\n%s", i, err, out)
		}
		if out, err := child(); err != nil {
			t.Fatalf("run %d (killed after %d ms): the next process failed: %v\n%s", i, after, err, out)
		}

		var sent []string
		body, _ := os.ReadFile(filepath.Join(dir, "sent"))
		for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
			var s string
			if line != "" && json.Unmarshal([]byte(line), &s) == nil {
				sent = append(sent, s)
			}
		}
		s, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		recorded := map[string]int{}
		rows, err := s.DB().Query(`SELECT content FROM channel_messages WHERE direction = 'outbound'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var c string
			_ = rows.Scan(&c)
			recorded[operatorChat+": "+c]++
		}
		rows.Close()
		notes, _ := s.ListNotifications(20)
		s.Close()
		answers += len(sent)

		// An answer that went out and was never recorded: the process died
		// between the two. What follows it may say the same again.
		unrec := map[int]bool{}
		for j, line := range sent {
			if recorded[line] > 0 {
				recorded[line]--
			} else {
				unrec[j] = true
				unrecorded++
			}
		}
		first := map[string]int{}
		for _, w := range killWords {
			at := []int{}
			for j, line := range sent {
				if strings.Contains(line, w) {
					at = append(at, j)
				}
			}
			inApp := false
			for _, n := range notes {
				inApp = inApp || strings.Contains(n.Body, w)
			}
			switch {
			case len(at) == 0 && inApp:
				told++ // whether its answer went cannot be known: said so in the app
				continue
			case len(at) == 0:
				t.Errorf("run %d (killed after %d ms): %s was never answered: sent %q", i, after, w, sent)
				continue
			}
			first[w] = at[0]
			for _, j := range at[1:] {
				if unrec[at[0]] {
					repeated++
				} else {
					t.Errorf("run %d (killed after %d ms): %s answered again though its answer was recorded: sent %q (line %d)", i, after, w, sent, j)
				}
			}
		}
		for k := 1; k < len(killWords); k++ {
			a, okA := first[killWords[k-1]]
			b, okB := first[killWords[k]]
			if okA && okB && a > b {
				t.Errorf("run %d (killed after %d ms): %s was answered before %s: %q", i, after, killWords[k], killWords[k-1], sent)
			}
		}
	}
	t.Logf("%d runs, %d killed, %d answers sent, %d sent and not recorded, %d said again after one of those, %d told in the app as unsure",
		runs, killed, answers, unrecorded, repeated, told)
	if killed < runs/2 {
		t.Errorf("only %d of %d runs were killed: the moments are too late", killed, runs)
	}
}

// writeKillEvents writes the three messages of a run, the same for each of its
// processes.
func writeKillEvents(t *testing.T, dir string) {
	t.Helper()
	var evs []bus.Event
	for _, w := range killWords {
		evs = append(evs, says(operatorChat, "tell me about "+w))
	}
	raw, _ := json.Marshal(evs)
	if err := os.WriteFile(filepath.Join(dir, "events.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
