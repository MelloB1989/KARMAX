package sched

import (
	"encoding/json"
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
	if ms[0].Target != "/job/src/node_modules" || ms[1].Mount().Env[0] != "GOMODCACHE=/cache/gomod" {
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
	out, err := hl.CacheOutArgs(h, "j1", m)
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(out, " "); !strings.Contains(s, "cp -a -l") || !strings.Contains(s, "mv -T") || !strings.HasSuffix(s, "sh "+m.Work+" "+m.Entry+" j1") {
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
	ev := x.Evict(300, "b")
	if len(ev) != 1 || ev[0].Key != "c" || x.TotalMB() != 400 {
		t.Errorf("evicted %v, total %d", ev, x.TotalMB())
	}
	ev = x.Evict(0)
	if len(ev) != 2 || ev[0].Key != "b" || ev[1].Key != "a" || len(x.Entries) != 0 {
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
