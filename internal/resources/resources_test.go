package resources

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
)

const sampleProbe = "cores 32\nload 1.25\nmemkb 50331648\ndiskkb 1048576000 524288000\n"

// fakeRunner answers per host name; a host with no answer is unreachable.
type fakeRunner struct {
	mu    sync.Mutex
	out   map[string]string
	calls []string
}

func (f *fakeRunner) Run(_ context.Context, h Host, script string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, h.Name)
	if script == "" {
		return "", errors.New("empty script")
	}
	if out, ok := f.out[h.Name]; ok {
		return out, nil
	}
	return "", errors.New("ssh: connect to host builder port 22: No route to host")
}

func testHosts() []Host {
	return []Host{
		{Name: "home-box", Role: RoleSelf},
		{Name: "builder", SSH: "ops@builder.example.com", Role: RoleBuild},
		{Name: "old-laptop", SSH: "spare-laptop", Role: RoleSpare},
	}
}

func TestUnreachableHostIsDownNotAnError(t *testing.T) {
	run := &fakeRunner{out: map[string]string{"home-box": sampleProbe, "builder": sampleProbe}}
	m := NewMonitor(testHosts(), run, time.Second)
	t0 := time.Date(2026, 11, 28, 14, 5, 0, 0, time.UTC)
	m.SetClock(func() time.Time { return t0 })

	if changed := m.Tick(context.Background()); len(changed) != 0 {
		t.Fatalf("the first look is not a change: %v", changed)
	}
	if len(run.calls) != 3 {
		t.Fatalf("every host is probed: %v", run.calls)
	}
	snap := m.Snapshot()
	if len(snap) != 3 || snap[0].Host.Name != "home-box" {
		t.Fatalf("configured order, self first: %+v", snap)
	}
	b, laptop := snap[1], snap[2]
	if !b.Up || b.Cores != 32 || b.Load1 != 1.25 || b.MemFreeMB != 48*1024 || b.DiskFreeMB != 500*1024 {
		t.Fatalf("builder parsed wrong: %+v", b)
	}
	if laptop.Up || laptop.Err == "" || !laptop.Since.Equal(t0) {
		t.Fatalf("an unreachable host is down since its first look: %+v", laptop)
	}
	if laptop.Err != "unreachable" || !strings.Contains(laptop.Detail, "No route") {
		t.Fatalf("classified: %q, logged: %q", laptop.Err, laptop.Detail)
	}
	if got := laptop.Line(); got != "old-laptop (spare): down since 28 Nov 14:05" {
		t.Fatalf("down line: %q", got)
	}

	// Still down an hour later: no change, and since does not move.
	t1 := t0.Add(time.Hour)
	m.SetClock(func() time.Time { return t1 })
	if changed := m.Tick(context.Background()); len(changed) != 0 {
		t.Fatalf("nothing changed: %v", changed)
	}
	if s := m.Snapshot()[2]; !s.Since.Equal(t0) || !s.Checked.Equal(t1) {
		t.Fatalf("since stays at the transition: %+v", s)
	}

	// It wakes up.
	run.out["old-laptop"] = "cores 4\nload 0.1\n"
	if changed := m.Tick(context.Background()); len(changed) != 1 || changed[0] != "old-laptop" {
		t.Fatalf("coming up is a change: %v", changed)
	}
	if s := m.Snapshot()[2]; !s.Up || !s.Since.Equal(t1) {
		t.Fatalf("up since it answered: %+v", s)
	}
}

func TestMonitorAlwaysKnowsSelf(t *testing.T) {
	m := NewMonitor([]Host{{Name: "builder", SSH: "ops@builder.example.com", Role: RoleBuild}}, &fakeRunner{}, 0)
	if s := m.Self(); s.Host.Name != "self" || s.Host.Role != RoleSelf || !s.Host.Local() {
		t.Fatalf("a self host is assumed: %+v", s.Host)
	}
	if s := m.Self(); s.Capacity() != "not checked yet" {
		t.Fatalf("before a probe: %q", s.Capacity())
	}
	if len(m.Others()) != 1 {
		t.Fatalf("others: %+v", m.Others())
	}
}

func TestProbeTimesOut(t *testing.T) {
	slow := RunnerFunc(func(ctx context.Context, h Host, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	m := NewMonitor([]Host{{Name: "builder", SSH: "ops@builder.example.com", Role: RoleBuild}}, slow, 20*time.Millisecond)
	done := make(chan struct{})
	go func() { m.Tick(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a silent host must not stall the tick")
	}
	for _, s := range m.Snapshot() {
		if s.Up {
			t.Fatalf("no answer is down: %+v", s)
		}
	}
}

func TestCapacityLine(t *testing.T) {
	s := Status{Host: Host{Name: "builder", Role: RoleBuild}, Checked: time.Now(), Up: true}
	parseProbe(sampleProbe, &s)
	want := "builder (build): up, 32 cores, load 1.2, 48 GB mem, 500 GB disk (50%) free"
	if got := s.Line(); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	bare := Status{Host: Host{Name: "mac", Role: RoleSpare}, Checked: time.Now(), Up: true}
	parseProbe("cores 8\nnonsense\n", &bare)
	if got := bare.Capacity(); got != "up, 8 cores, load 0.0 free" {
		t.Fatalf("partial probe: %q", got)
	}
}

type kv map[string]string

func (m kv) get(g, k string) (string, bool, error) { v, ok := m[g+"/"+k]; return v, ok, nil }
func (m kv) set(g, k, v string, _ time.Duration) error {
	m[g+"/"+k] = v
	return nil
}

func TestDiskWarningOnceADayNamingDirectories(t *testing.T) {
	store := kv{}
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.Local)
	var got []sources.Event
	newWatch := func() *Watch {
		return &Watch{
			StateDir: "/home/op/.karmax", Home: "/home/op", Account: "home-box",
			// 500 GB disk, 15 GB free: under 20 GB, which is more than 10%.
			Disk: func(string) (int64, int64, error) { return 500 * 1024, 15 * 1024, nil },
			Sizes: func(_ context.Context, dir string) ([]DirSize, error) {
				if dir == "/home/op/.karmax" {
					return []DirSize{{"/home/op/.karmax/logs", 2048}, {"/home/op/.karmax/sessions", 90 * 1024}}, nil
				}
				return []DirSize{{"/home/op/.cache", 40 * 1024}, {"/home/op/code", 120 * 1024}}, nil
			},
			Get: store.get, Set: store.set,
			Publish: func(e sources.Event) error { got = append(got, e); return nil },
			Now:     func() time.Time { return now },
		}
	}
	w := newWatch()
	fired, err := w.Check(context.Background())
	if err != nil || !fired || len(got) != 1 {
		t.Fatalf("fired=%v err=%v events=%d", fired, err, len(got))
	}
	e := got[0]
	if e.Source != "host" || e.Account != "home-box" || e.Type != "disk.low" || !e.Urgent {
		t.Fatalf("event: %+v", e)
	}
	for _, want := range []string{"/home/op/.karmax/sessions", "/home/op/.karmax/logs", "/home/op/code", "/home/op/.cache", "15 GB free"} {
		if !strings.Contains(e.Summary+e.Title, want) {
			t.Fatalf("the warning names %q:\n%s\n%s", want, e.Title, e.Summary)
		}
	}
	if strings.Index(e.Summary, "sessions") > strings.Index(e.Summary, "logs") {
		t.Fatalf("largest first:\n%s", e.Summary)
	}

	// Again the same day, and after a restart: nothing.
	if fired, _ := w.Check(context.Background()); fired {
		t.Fatal("twice in a day")
	}
	if fired, _ := newWatch().Check(context.Background()); fired {
		t.Fatal("a restart must not send it again")
	}
	// The next day it is said again.
	now = now.Add(24 * time.Hour)
	if fired, _ := w.Check(context.Background()); !fired || len(got) != 2 {
		t.Fatal("the next day it is said again")
	}
}

func TestDiskWatchQuietWithRoom(t *testing.T) {
	w := &Watch{
		StateDir: "/home/op/.karmax",
		// 1 TB disk, 90 GB free: 9%, under the 10% line (~102 GB).
		Disk:    func(string) (int64, int64, error) { return 1024 * 1024, 90 * 1024, nil },
		Sizes:   func(context.Context, string) ([]DirSize, error) { return nil, nil },
		Publish: func(sources.Event) error { return nil },
	}
	if fired, _ := w.Check(context.Background()); !fired {
		t.Fatal("9% free of a large disk is low: the percentage is the larger amount")
	}
	w2 := &Watch{
		StateDir: "/home/op/.karmax",
		Disk:     func(string) (int64, int64, error) { return 1024 * 1024, 200 * 1024, nil },
		Publish:  func(sources.Event) error { t.Fatal("published with room to spare"); return nil },
	}
	if fired, err := w2.Check(context.Background()); fired || err != nil {
		t.Fatalf("fired=%v err=%v", fired, err)
	}
	if got := (&Watch{}).Threshold(100 * 1024); got != 20*1024 {
		t.Fatalf("a small disk's line is 20 GB: %d", got)
	}
	if got := (&Watch{MinFreePercent: 25, MinFreeGB: 1}).Threshold(100 * 1024); got != 25*1024 {
		t.Fatalf("configured: %d", got)
	}
}

func TestSecretGroupsAreNamesOnly(t *testing.T) {
	dir := t.TempDir()
	for _, g := range []string{"openai", "aws-prod", ".hidden"} {
		if err := os.MkdirAll(filepath.Join(dir, g), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, g, "token"), []byte("sk-not-a-real-secret-123"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "loose.env"), []byte("PASSWORD=hunter2"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := SecretGroups(dir)
	if strings.Join(got, ",") != "aws-prod,openai" {
		t.Fatalf("groups: %v", got)
	}
	for _, g := range got {
		if strings.Contains(g, "sk-") || strings.Contains(g, "hunter2") || strings.Contains(g, "token") {
			t.Fatalf("a secret leaked: %v", got)
		}
	}
	if SecretGroups(filepath.Join(dir, "missing")) != nil || SecretGroups("") != nil {
		t.Fatal("no directory, no groups")
	}
}

func TestBriefs(t *testing.T) {
	m := NewMonitor(testHosts(), &fakeRunner{out: map[string]string{"home-box": sampleProbe, "builder": sampleProbe}}, time.Second)
	m.Tick(context.Background())
	b := SessionBrief(m.Snapshot(), true)
	for _, want := range []string{HeavyWorkRule, "- builder (build, up at ", "- old-laptop (spare, down at ", "home-box (self, up at ", StatusHint} {
		if !strings.Contains(b, want) {
			t.Fatalf("brief lacks %q:\n%s", want, b)
		}
	}
	// Item 8: a file a session could commit never says how to reach a host.
	for _, never := range []string{"ops@builder.example.com", "spare-laptop", "ssh "} {
		if strings.Contains(b, never) {
			t.Fatalf("brief carries %q:\n%s", never, b)
		}
	}
	g := GuardPrompt(m.Hosts())
	if !strings.Contains(g, HeavyWorkRule) || !strings.Contains(g, "builder (build), old-laptop (spare)") || strings.Contains(g, "home-box") {
		t.Fatalf("guard: %s", g)
	}
	if strings.Contains(g, ", up)") || strings.Contains(g, "down") || strings.Contains(g, "load") {
		t.Fatalf("the guard names no live state: %s", g)
	}
}

// Item 7 (second review): the guard goes on a command line, which every local
// user can read in ps: names and roles only.
func TestGuardNamesNoDestination(t *testing.T) {
	g := GuardPrompt(testHosts())
	for _, never := range []string{"ops@", "builder.example.com", "spare-laptop", "ssh "} {
		if strings.Contains(g, never) {
			t.Fatalf("the guard carries %q: %s", never, g)
		}
	}
	if !strings.Contains(g, StatusHint) {
		t.Fatalf("the guard does not say where to look: %s", g)
	}
}

// Item 5 (second review): with the guard off the brief still lists the
// machines, without the rule.
func TestBriefWithoutTheRule(t *testing.T) {
	b := SessionBrief(NewMonitor(testHosts(), &fakeRunner{}, time.Second).Snapshot(), false)
	if strings.Contains(b, HeavyWorkRule) || !strings.Contains(b, "builder (build") {
		t.Fatalf("brief: %s", b)
	}
}
