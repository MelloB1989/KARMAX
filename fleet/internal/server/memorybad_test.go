package server

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// A file that is bad does not say who else reads a session, so nobody has memory while it is.

const viewsAlone = "  viewers:\n    logins: [bob@example.com]\n    allow: [{api: desk.view, sessions: [\"*\"]}]\n"

func (r *memoryRig) tells(ctx context.Context, words string) (string, bool) {
	r.t.Helper()
	r.writes(ctx, "mine", words)
	n := len(r.asked)
	got := r.hook("mine", words, false)
	return got, len(r.asked) > n || strings.Contains(got, "Kestrel.")
}

func bossOf() context.Context {
	return context.WithValue(context.Background(), callerKey{}, &Caller{Login: "boss@example.net", Role: string(fleetapi.RoleAdmin), Person: who.Person{Login: "boss@example.net"}})
}

func TestNobodyHasMemoryWhileTheFileIsBad(t *testing.T) {
	good := sharedGroups("")
	for name, spoil := range map[string]func(r *memoryRig){
		"does not parse": func(r *memoryRig) { r.m.write(good + "colour: red\n") },
		"cut short":      func(r *memoryRig) { r.m.write(good[:strings.Index(good, "reach: shared")]) },
		"emptied":        func(r *memoryRig) { r.m.write("") },
		"gone":           func(r *memoryRig) { _ = os.Remove(r.m.file) },
		"gone, then empty": func(r *memoryRig) {
			_ = os.Remove(r.m.file)
			r.m.g.now()
			r.m.write("")
		},
		"cannot be read":      func(r *memoryRig) { _ = os.Remove(r.m.file); _ = os.Mkdir(r.m.file, 0o700) },
		"a reach misspelt":    func(r *memoryRig) { r.m.write(strings.ReplaceAll(good, "reach: shared", "reach: shraed")) },
		"a reach that is off": func(r *memoryRig) { r.m.write(strings.ReplaceAll(good, "reach: shared", "reach: all")) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newSharedRig(t, "acme", "")
			m := ChatMemory{Groups: r.m.g, Ask: r.Ask, KeepOwn: r.Keep, Admins: func(string) bool { return true }, Admin: func(agentchat.Chat) bool { return true }}
			c := agentchat.Chat{ID: "c1", Profile: "help", Owner: "boss@example.net", Admin: true}
			boss := who.Person{Login: "boss@example.net"}
			for who, ctx := range map[string]context.Context{"ada": r.by("ada@example.com"), "an admin": bossOf()} {
				if _, told := r.tells(ctx, who); !told {
					t.Fatalf("%s is told nothing at first", who)
				}
			}
			if m.Reach(c, boss) == "" {
				t.Fatal("an admin's chat has none at first")
			}
			before := r.by("ada@example.com") // her groups are still those of the good file
			spoil(r)
			for who, ctx := range map[string]context.Context{"ada": before, "an admin": bossOf()} {
				if got, told := r.tells(ctx, who+" again"); told || got != "" {
					t.Errorf("%s: told %v, said %q", who, told, got)
				}
			}
			if got := r.hook("mine", "Kestrel", true); strings.Contains(got, "Kestrel.") || !strings.Contains(got, errMemoryOff.Error()) {
				t.Errorf("a search: %q", got)
			}
			if got := m.Reach(c, boss); got != "" {
				t.Errorf("an admin's chat: %q", got)
			}
			if _, err := m.Notes(t.Context(), c, boss, "Kestrel", true); !errors.Is(err, errMemoryOff) {
				t.Errorf("an admin's chat searches: %v", err)
			}
			if got := m.Keep(t.Context(), c, boss, "x", false); !strings.Contains(got, errMemoryOff.Error()) {
				t.Errorf("an admin's chat keeps: %q", got)
			}
			every := func(allow.Rule) bool { return true }
			if _, err := r.m.g.SharedAsker(boss, nil, true, nil, every, nil); !errors.Is(err, errMemoryOff) {
				t.Errorf("SharedAsker: %v", err)
			}
			if w := r.m.g.Warning(); !strings.Contains(strings.ToLower(w), "nobody has memory") {
				t.Errorf("warning %q", w)
			}
			_ = os.Remove(r.m.file)
			r.m.write(good)
			if _, told := r.tells(r.by("ada@example.com"), "and now"); !told || r.m.g.Warning() != "" {
				t.Errorf("good again: told %v, warning %q", told, r.m.g.Warning())
			}
		})
	}
}

// The group of a reader without the right is cut off the file, and its writer still stands there.
func TestAReaderCutOffTheFileStillReads(t *testing.T) {
	r := newSharedRig(t, "acme", viewsAlone)
	ada := r.by("ada@example.com")
	if got, told := r.tells(ada, "one"); told || !strings.Contains(got, "the group viewers") {
		t.Fatalf("at first: %q", got)
	}
	whole := sharedGroups(viewsAlone)
	r.m.write(whole[:strings.Index(whole, "bob@")])
	if len(r.m.g.Of(tailnet.Who{Login: "ada@example.com"})) != 1 || len(r.m.g.Of(tailnet.Who{Login: "bob@example.com"})) != 0 {
		t.Fatal("ada has lost her other rights, or bob is still named")
	}
	if got, told := r.tells(ada, "two"); told {
		t.Errorf("told while bob may still read it: %q", got)
	}
	r.m.write(whole)
	if _, told := r.tells(r.by("ada@example.com"), "three"); told {
		t.Error("bob reads again, and it is told")
	}
	r.m.write(sharedGroups(""))
	if _, told := r.tells(r.by("ada@example.com"), "four"); !told {
		t.Error("bob is really gone, and nothing is told")
	}
}

func TestAFleetWithoutAFileHasMemoryAsBefore(t *testing.T) {
	r := newMemoryRig(t)
	g := &Groups{Path: r.m.file + ".never", Boundary: "acme"}
	if _, err := g.SharedAsker(who.Person{Login: "boss@example.net"}, nil, true, nil, func(allow.Rule) bool { return true }, nil); err != nil || g.Warning() != "" {
		t.Errorf("%v, warning %q", err, g.Warning())
	}
}

func TestMemoryWaitsForAChangeToSettle(t *testing.T) {
	r := newSharedRig(t, "acme", "")
	r.tells(r.by("ada@example.com"), "one")
	r.m.g.Settle, r.m.g.clock = GroupsSettle, nil // the real time
	r.m.write(sharedGroups("") + "# changed\n")
	if got, told := r.tells(r.by("ada@example.com"), "two"); !told {
		t.Errorf("a change that settles in time: %q", got)
	}
	r.m.g.Settle = time.Hour
	r.m.write(sharedGroups(viewsAlone))
	if got, told := r.tells(r.by("ada@example.com"), "three"); told || got != "" {
		t.Errorf("a change that does not settle: told %v, said %q", told, got)
	}
	if r.m.g.Warning() != "" {
		t.Errorf("warning %q", r.m.g.Warning())
	}
}

func TestTheFirstReadSettlesToo(t *testing.T) {
	r := newSharedRig(t, "acme", "")
	now := time.Unix(1790000000, 0)
	g := &Groups{Path: r.m.file, Boundary: "acme", Settle: GroupsSettle, clock: func() time.Time { return now }}
	if len(g.now()) != 1 {
		t.Fatal("the rights wait too")
	}
	if _, err := g.memory(); !errors.Is(err, errSettles) {
		t.Errorf("at the start: %v", err)
	}
	now = now.Add(GroupsSettle)
	if _, err := g.memory(); err != nil {
		t.Errorf("once it settled: %v", err)
	}
}

// A group whose OS user is not checked yet is not among the groups, and its people may read all the same in a moment.
func TestMemoryWaitsForTheUsersToBeChecked(t *testing.T) {
	r := newSharedRig(t, "acme", "  runners:\n    logins: [bob@example.com]\n    user: runner\n    allow: [{api: desk.view, sessions: [\"*\"]}]\n")
	checked := make(chan struct{})
	g := &Groups{Path: r.m.file, Boundary: "acme", CheckUser: func(context.Context, string) error { <-checked; return nil }}
	if _, err := g.memory(); !errors.Is(err, errSettles) {
		t.Errorf("before the check: %v", err)
	}
	close(checked)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := g.memory(); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}

// What was told by the groups of before a change is not asked with.
func TestAReachOfBeforeAChangeIsNotUsed(t *testing.T) {
	r := newSharedRig(t, "acme", "")
	ada := who.Person{Login: "ada@example.com"}
	c := agentchat.Chat{ID: "c1", Profile: "help", Owner: ada.Login}
	is := ChatMemory{Groups: r.m.g}.reach(c, ada)
	if _, err := r.m.g.asker(ada, is); err != nil {
		t.Fatal(err)
	}
	r.m.write(sharedGroups(viewsAlone))
	if a, err := r.m.g.asker(ada, is); !errors.Is(err, errSettles) {
		t.Errorf("%+v, %v", a, err)
	}
}

// A group whose OS user fails its check reads the notes once it passes again.
func TestAGroupWhoseUserFailsStillReads(t *testing.T) {
	r := newSharedRig(t, "acme", "  runners:\n    logins: [bob@example.com]\n    user: runner\n    allow: [{api: desk.view, sessions: [\"team-*\"]}]\n")
	var mu sync.Mutex
	fails := errors.New("sudo: a password is required")
	g := &Groups{Path: r.m.file, Boundary: "acme", CheckUser: func(context.Context, string) error { mu.Lock(); defer mu.Unlock(); return fails }}
	r.Groups = g
	bob := func() int { return len(g.Of(tailnet.Who{Login: "bob@example.com"})) }
	wait := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	wait("the user is not checked", func() bool { _, err := g.memory(); return err == nil })
	look := func(when string) {
		t.Helper()
		for session, told := range map[string]bool{"team-1": false, "mine": true} {
			n := len(r.asked)
			r.writes(r.by("ada@example.com"), session, when)
			got := r.hook(session, when, false)
			if (len(r.asked) > n) != told || strings.Contains(got, "Kestrel.") != told {
				t.Errorf("%s, %s: want told %v, said %q", when, session, told, got)
			}
		}
		if is, some := g.actsAs(memoryReach{Reach: "all"}, fleetapi.DeskSession{Name: "x", User: "runner"}, "ada@example.com", nil); !some || !is.None {
			t.Errorf("%s: whoever starts sessions as the OS user is not counted: %+v", when, is)
		}
	}
	if bob() != 0 {
		t.Fatal("bob has rights though the user failed")
	}
	look("while it fails")
	mu.Lock()
	fails = nil
	mu.Unlock()
	g.mu.Lock()
	g.checkUsers()
	g.mu.Unlock()
	wait("bob has no rights again", func() bool { return bob() == 1 })
	look("once it passes")
}

// The same for whoever may write in another session of the OS user.
func TestAWriterWhoseGroupsUserFailsIsCounted(t *testing.T) {
	r := newSharedRig(t, "acme", "  runners:\n    logins: [bob@example.com]\n    user: runner\n    allow: [{api: desk.send, sessions: [\"team-*\"]}]\n")
	g := &Groups{Path: r.m.file, Boundary: "acme", CheckUser: func(context.Context, string) error { return errors.New("no") }}
	mine, team := fleetapi.DeskSession{Name: "mine", User: "ada"}, fleetapi.DeskSession{Name: "team-1", User: "ada"}
	if is, some := g.writeAs(memoryReach{Reach: "all"}, mine, []fleetapi.DeskSession{mine, team}, "ada@example.com", nil); !some || !is.None {
		t.Errorf("not counted: %+v", is)
	}
}
