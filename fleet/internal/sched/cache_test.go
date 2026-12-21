package sched

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestCacheKey(t *testing.T) {
	fsys := fstest.MapFS{
		"package-lock.json":    {Data: []byte(`{"lockfileVersion":3}`)},
		"yarn.lock":            {Data: []byte("# yarn")},
		"go.sum":               {Data: []byte("example.com/m v1.0.0 h1:x=\n")},
		"requirements.txt":     {Data: []byte("requests==2\n")},
		"requirements-dev.txt": {Data: []byte("pytest==8\n")},
		"sub/go.sum":           {Data: []byte("ignored")},
	}
	ms, err := cfg.CacheKey(fsys, "sha256:abc", "j1")
	if err != nil {
		t.Fatal(err)
	}
	var tools []string
	for _, m := range ms {
		tools = append(tools, m.Tool)
		if len(m.Key) != 64 || m.Entry != "/var/lib/fleet/cache/"+m.Tool+"/"+m.Key || m.Work != "/var/lib/fleet/jobs/j1/cache/"+m.Tool {
			t.Errorf("mount %+v", m)
		}
	}
	if got := strings.Join(tools, " "); got != "yarn go pip" {
		t.Errorf("tools %q", got)
	}
	if got := strings.Join(ms[2].Lockfiles, " "); got != "requirements-dev.txt requirements.txt" {
		t.Errorf("pip lockfiles %q", got)
	}
	if ms[0].Target != "/job/src/node_modules" || strings.Join(ms[1].Mount().Env, " ") != "GOMODCACHE=/cache/gomod GOFLAGS=-modcacherw" {
		t.Errorf("targets %+v", ms)
	}

	again, _ := cfg.CacheKey(fsys, "sha256:abc", "j2")
	other, _ := cfg.CacheKey(fsys, "sha256:def", "j1")
	if again[1].Key != ms[1].Key || other[1].Key == ms[1].Key {
		t.Error("key must depend on the image digest and not the job")
	}
	fsys["go.sum"] = &fstest.MapFile{Data: []byte("changed")}
	changed, _ := cfg.CacheKey(fsys, "sha256:abc", "j1")
	if changed[1].Key == ms[1].Key || changed[0].Key != ms[0].Key {
		t.Error("key must follow the lockfile's contents")
	}

	none, err := cfg.CacheKey(fstest.MapFS{"go.sum": {Mode: 0o755 | 1<<31}}, "d", "j1")
	if err != nil || len(none) != 0 {
		t.Errorf("a directory named go.sum: %+v %v", none, err)
	}
	if _, err := cfg.CacheKey(fsys, "d", "../x"); err == nil {
		t.Error("bad id accepted")
	}
	if _, err := cfg.CacheKey(fstest.MapFS{}, "d", "j1"); err != nil {
		t.Error(err)
	}
}

func TestCacheArgs(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	m := CacheMount{Tool: "go", Key: "k1", Entry: "/var/lib/fleet/cache/go/k1", Work: "/var/lib/fleet/jobs/j1/cache/go"}
	in, err := cfg.CacheInArgs(h, "j1", m)
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(in, " "); !strings.Contains(s, "--reflink=auto") || !strings.HasSuffix(s, "sh "+m.Entry+" "+m.Work) ||
		!strings.Contains(s, "dst=/var/lib/fleet/cache,readonly") {
		t.Errorf("in %s", s)
	}
	hl := cfg
	hl.CacheHardlink = true
	if in, _ := hl.CacheInArgs(h, "j1", m); strings.Contains(strings.Join(in, " "), "cp -a -l") {
		t.Errorf("a job's copy shares inodes with the entry: %s", in)
	}
	out, err := hl.CacheOutArgs(h, "j1", m)
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(out, " "); !strings.Contains(s, "cp -a -l") || !strings.Contains(s, "mv -T") || !strings.HasSuffix(s, "sh "+m.Work+" "+m.Entry+" j1 /var/lib/fleet/jobs/j1") {
		t.Errorf("out %s", s)
	}
	ev, err := cfg.EvictArgs(h, []CacheEntry{{Tool: "go", Key: "k1"}, {Tool: "npm", Key: "k2"}})
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(ev, " "); !strings.HasSuffix(s, "rm -rf -- /var/lib/fleet/cache/go/k1 /var/lib/fleet/cache/npm/k2") {
		t.Errorf("evict %s", s)
	}
	if _, err := cfg.EvictArgs(h, []CacheEntry{{Tool: "go", Key: "../.."}}); err == nil {
		t.Error("bad key accepted")
	}
	if _, err := (Config{}).EvictArgs(h, nil); err == nil {
		t.Error("no image accepted")
	}
	if _, err := cfg.CacheInArgs(h, "", m); err == nil {
		t.Error("bad id accepted")
	}
	if _, err := cfg.CacheOutArgs(h, "", m); err == nil {
		t.Error("bad id accepted")
	}
}

func TestCacheIndex(t *testing.T) {
	var x CacheIndex
	x.Touch("go", "a", 100, t0)
	x.Touch("npm", "b", 300, t0.Add(time.Minute))
	x.Touch("pip", "c", 200, t0.Add(2*time.Minute))
	x.Touch("go", "a", -1, t0.Add(3*time.Minute)) // a is now the newest, size kept
	x.Touch("go", "a", -1, t0)                    // an older touch never moves it back
	if x.TotalMB() != 600 || x.Entries["go/a"].SizeMB != 100 || !x.Entries["go/a"].LastUsed.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("index %+v", x)
	}
	if ev := x.Evict(1000); ev != nil {
		t.Errorf("evicted under budget: %v", ev)
	}
	// b is kept, so c then a, least recently used first, go until 300 fits.
	ev := x.Evict(300, "b")
	if len(ev) != 2 || ev[0].Key != "c" || ev[1].Key != "a" || x.TotalMB() != 300 {
		t.Errorf("evicted %v, total %d", ev, x.TotalMB())
	}
	if ev := x.Evict(200, "b"); ev != nil || x.TotalMB() != 300 {
		t.Errorf("evicted a kept entry: %v", ev)
	}
	ev = x.Evict(0)
	if len(ev) != 1 || ev[0].Key != "b" || len(x.Entries) != 0 {
		t.Errorf("evicted %v", ev)
	}

	x.Touch("go", "z", 1, t0)
	x.Touch("go", "y", 1, t0)
	if ev := x.Evict(1); len(ev) != 1 || ev[0].Key != "y" {
		t.Errorf("tie should evict by name: %v", ev)
	}
	b, err := json.Marshal(x)
	if err != nil {
		t.Fatal(err)
	}
	var back CacheIndex
	if err := json.Unmarshal(b, &back); err != nil || back.Entries["go/z"].SizeMB != 1 {
		t.Errorf("round trip %s %v", b, err)
	}
}

// TestCacheScripts runs the cache copy scripts for real, with the helper
// container's prefix dropped.
func TestCacheScripts(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	for _, hardlink := range []bool{false, true} {
		t.Run(fmt.Sprint("hardlink=", hardlink), func(t *testing.T) { testCacheScripts(t, hardlink) })
	}
}

func testCacheScripts(t *testing.T, hardlink bool) {
	root := t.TempDir()
	c := Config{Image: "img", JobRoot: filepath.Join(root, "jobs"), CacheRoot: filepath.Join(root, "cache"), CacheHardlink: hardlink}
	h := host("build-1", 1, 1, 1)
	ms, err := c.CacheKey(fstest.MapFS{"go.sum": {Data: []byte("x")}}, "d", "j1")
	if err != nil {
		t.Fatal(err)
	}
	m := ms[0]
	run := func(argv []string) (string, int) {
		i := slices.Index(argv, "sh")
		out, err := exec.Command(argv[i], argv[i+1:]...).Output()
		return strings.TrimSpace(string(out)), exitCode(err)
	}
	in, _ := c.CacheInArgs(h, "j1", m)
	if _, code := run(in); code != 0 {
		t.Fatalf("cache in on a miss: exit %d", code)
	}
	jobDir := c.JobDir("j1")
	if err := os.WriteFile(filepath.Join(m.Work, "mod.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _ := c.CacheOutArgs(h, "j1", m)
	if _, code := run(out); code != 3 {
		t.Errorf("saved with no exit file: exit %d", code)
	}
	os.WriteFile(filepath.Join(jobDir, "exit"), []byte("1\n"), 0o644)
	if _, code := run(out); code != 3 {
		t.Errorf("saved after a failed job: exit %d", code)
	}
	if _, err := os.Stat(m.Entry); !os.IsNotExist(err) {
		t.Fatalf("entry written after a failure: %v", err)
	}
	os.WriteFile(filepath.Join(jobDir, "cache-ok"), nil, 0o644)
	if mb, code := run(out); code != 0 || mb != "1" {
		t.Fatalf("save after cache-ok: exit %d, %q", code, mb)
	}

	// A second job writing its copy must not change the entry.
	ms2, _ := c.CacheKey(fstest.MapFS{"go.sum": {Data: []byte("x")}}, "d", "j2")
	in2, _ := c.CacheInArgs(h, "j2", ms2[0])
	if _, code := run(in2); code != 0 {
		t.Fatal("cache in on a hit")
	}
	if err := os.WriteFile(filepath.Join(ms2[0].Work, "mod.txt"), []byte("poison"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Entry, "mod.txt")); string(b) != "v1" {
		t.Errorf("entry now holds %q", b)
	}
}
