package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

// An emptied file takes nothing away for ten minutes, and gives nothing back; groups: {} takes all away.
func TestAnEmptiedFile(t *testing.T) {
	t.Parallel()
	code := func(m *memberRig, ip string) int { return m.do(ip, "GET", "/v1/tasks", "").Code }
	later := func(m *memberRig, d time.Duration) { m.mu.Lock(); defer m.mu.Unlock(); m.now = m.now.Add(d) }
	for _, empty := range []string{"", "\n\n", "# groups:\n", "---\n"} {
		m := newMemberRig(t, memberGroups)
		if code(m, adaIP) != 200 {
			t.Fatal("she is refused at first")
		}
		m.write(empty)
		if code(m, adaIP) != 200 || !strings.Contains(m.g.Warning(), "groups: {}") {
			t.Errorf("%q: %d, warning %q", empty, code(m, adaIP), m.g.Warning())
		}
		later(m, BrokenGrace+time.Second)
		if code(m, adaIP) != 403 || code(m, opIP) != 200 {
			t.Errorf("%q: after ten minutes", empty)
		}
		m.write(memberGroups)
		if code(m, adaIP) != 200 || m.g.Warning() != "" {
			t.Errorf("%q: good again", empty)
		}
		m.write("groups: {}\n")
		if code(m, adaIP) != 403 || m.g.Warning() != "" {
			t.Errorf("groups: {}: %d, warning %q", code(m, adaIP), m.g.Warning())
		}
		m.write(empty)
		if code(m, adaIP) != 403 || m.g.Warning() != "" {
			t.Errorf("%q after no groups: warning %q", empty, m.g.Warning())
		}
	}
	m := newMemberRig(t, memberGroups)
	code(m, bobIP)
	m.write(strings.Replace(memberGroups, "domain: example.org", "domain: example.net", 1) + "    colour: red\n")
	if code(m, bobIP) != 403 {
		t.Fatal("bob is no longer named")
	}
	if m.write(""); code(m, bobIP) != 403 || code(m, adaIP) != 200 {
		t.Error("the empty file gave bob his right back, or took ada's")
	}
	if m = newMemberRig(t, ""); code(m, adaIP) != 403 || m.g.Warning() != "" {
		t.Error("a start with an empty file is a fleet without groups")
	}
}

// What a file says while it is saved does not count: empty, gone, or cut short before a limit.
func TestAFileCountsOnceItIsSaved(t *testing.T) {
	t.Parallel()
	const whole = "groups:\n  a:\n    logins: [ada@example.com]\n    allow:\n      - api: agents.chat\n        profiles: [help]\n        open: 1\n        day: 2\n" +
		"profiles:\n  help: {agents: [agent-07], repos: [web]}\n"
	first := "profiles:\n  help: {agents: [agent-07], repos: [web]}\n" + whole[:strings.Index(whole, "profiles:\n  help:")]
	cut := strings.TrimSuffix(first, "        open: 1\n        day: 2\n")
	m := newMemberRig(t, first)
	at := time.Unix(1790000000, 0)
	m.g.clock = func() time.Time { m.mu.Lock(); defer m.mu.Unlock(); return at }
	limits := func() (open int, there bool) {
		for _, r := range m.g.now()["a"].Allow {
			if r.API == allow.AgentsChat {
				return r.Open, true
			}
		}
		return 0, false
	}
	if n, ok := limits(); !ok || n != 1 {
		t.Fatalf("at first: %d %v", n, ok)
	}
	if c, err := custom.Parse(m.file, []byte(cut)); err != nil || c.Groups["a"].Allow[0].Open != 0 {
		t.Fatalf("cut short it is good, and has no limit: %v", err)
	}
	m.g.Settle = time.Hour // its timer is not waited for here
	pass := func(d time.Duration) { m.mu.Lock(); defer m.mu.Unlock(); at = at.Add(d) }
	for name, save := range map[string]func(){
		"empty": func() { m.write("") }, "cut short": func() { m.write(cut) }, "broken": func() { m.write("groups: [") },
		"gone": func() { _ = os.Remove(m.file) },
	} {
		save()
		for range 3 {
			if n, ok := limits(); !ok || n != 1 {
				t.Errorf("%s for a moment: %d %v", name, n, ok)
			}
			pass(10 * time.Minute)
		}
		m.write(first)
		if n, ok := limits(); !ok || n != 1 || m.g.Warning() != "" {
			t.Errorf("after %s: %d %v", name, n, ok)
		}
	}
	m.write(cut)
	limits()
	pass(time.Hour)
	if n, ok := limits(); !ok || n != 0 {
		t.Errorf("once it settled it counts: %d %v", n, ok)
	}
}

// A file that never stays as it is counts all the same, ten times the quiet after it began to change.
func TestAFileThatKeepsChangingCounts(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, memberGroups)
	at := time.Unix(1790000000, 0)
	m.g.clock = func() time.Time { m.mu.Lock(); defer m.mu.Unlock(); return at }
	m.g.now()
	m.g.Settle = time.Hour // its timer is not waited for here
	for round := range 2 {
		for n := range 21 {
			m.write(fmt.Sprintf("groups: {}\n# %d %d\n", round, n))
			groups := m.g.now()
			if counts := round > 0 || n == 20; counts != (len(groups) == 0) {
				t.Fatalf("round %d, change %d: %d groups", round, n, len(groups))
			}
			if n < 20 {
				m.mu.Lock()
				at = at.Add(m.g.Settle / 2)
				m.mu.Unlock()
			}
		}
	}
	m.write(memberGroups)
	if len(m.g.now()) != 0 {
		t.Error("the next change counts at once")
	}
}

// A text that a save would refuse for saying nothing is refused by the check too, and no other.
func TestTheCheckRefusesAnEmptyText(t *testing.T) {
	t.Parallel()
	m := newMemberRig(t, memberGroups)
	for text, ok := range map[string]bool{"": false, "# groups:\n": false, "---\n": false, "groups: {}\n": true, memberGroups: true} {
		if _, err := m.g.check(text); (err == nil) != ok || !ok && !errors.Is(err, errEmpty) {
			t.Errorf("%q: %v", text, err)
		}
	}
	if m = newMemberRig(t, ""); m.g.Warning() != "" {
		t.Fatal(m.g.Warning())
	}
	if _, err := m.g.check(""); err != nil {
		t.Errorf("without groups it takes nothing away: %v", err)
	}
}

// A stream outlives a file that is saved in place, and a right that is taken away ends it soon, though nobody asks.
func TestAStreamOutlivesASave(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	m.write(settingGroups)
	id := chats + "/" + m.chat(adaIP, `{"profile":"helpdesk"}`).ID
	m.g.Settle, m.g.clock = GroupsSettle, nil
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go m.g.Run(ctx)
	s := streamOf(t, m.h, adaIP, id+"/stream", "")
	s.until("its status", named("status", ""))
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		for _, text := range []string{"", settingGroups[:len(settingGroups)/2], settingGroups} {
			if err := os.WriteFile(m.file, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for quiet, over := time.After(2*streamLook), false; !over; {
		select {
		case _, open := <-s.got:
			if !open {
				t.Fatal("a save ended it")
			}
		case <-quiet:
			over = true
		}
	}
	m.write("groups: {}\n")
	for late := time.After(5 * time.Second); ; {
		select {
		case _, open := <-s.got:
			if !open {
				return
			}
		case <-late:
			t.Fatal("it goes on without a right")
		}
	}
}
