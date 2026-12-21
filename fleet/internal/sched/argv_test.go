package sched

import (
	"slices"
	"strings"
	"testing"
)

var cfg = Config{Image: "fleet-agent:1", User: "1000:1000", Network: "bridge"}

func TestRunArgs(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	j := job("j1", 2.5, 4096, 0)
	j.Task, j.Agent = "task-1", "agent-03"
	j.Env, j.Secrets = []string{"CI"}, []string{"npm-token"}
	j.Cmd = []string{"go", "test", "./..."}
	m := CacheMount{Work: "/var/lib/fleet/jobs/j1/cache/go", Target: "/cache/gomod", Env: []string{"GOMODCACHE=/cache/gomod"}}
	got, err := cfg.RunArgs(h, j, "fleet-agent:1", cfg.JobDir("j1"), []Mount{m.Mount(), {Source: "/x", Target: "/y", ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	want := "docker --context build-1 run -d --rm --name fleet-job-j1" +
		" --label fleet.job=j1 --label fleet.task=task-1 --label fleet.agent=agent-03" +
		" --cpus 2.5 --memory 4096m --memory-swap 4096m --network bridge --user 1000:1000" +
		" --mount type=bind,src=/var/lib/fleet/jobs/j1,dst=/job --workdir /job/src" +
		" --mount type=bind,src=/var/lib/fleet/jobs/j1/cache/go,dst=/cache/gomod -e GOMODCACHE=/cache/gomod" +
		" --mount type=bind,src=/x,dst=/y,readonly" +
		" -e CI --env-file /dev/shm/fleet/j1.env -e FLEET_JOB=j1 -e FLEET_ARTIFACTS=/job/artifacts" +
		" fleet-agent:1 go test ./..."
	if s := strings.Join(got, " "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}

	bare := Job{ID: "j2", Cmd: []string{"true"}}
	got, err = Config{}.RunArgs(h, bare, "img", "/d", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--cpus", "--memory", "--network", "--user", "--env-file"} {
		if slices.Contains(got, flag) {
			t.Errorf("unexpected %s in %v", flag, got)
		}
	}
}

func TestRunArgsErrors(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	ok := Job{ID: "j1", Cmd: []string{"true"}}
	cases := map[string]func() ([]string, error){
		"no exec":   func() ([]string, error) { return cfg.RunArgs(Host{Name: "x"}, ok, "img", "/d", nil) },
		"bad id":    func() ([]string, error) { j := ok; j.ID = "../etc"; return cfg.RunArgs(h, j, "img", "/d", nil) },
		"no cmd":    func() ([]string, error) { j := ok; j.Cmd = nil; return cfg.RunArgs(h, j, "img", "/d", nil) },
		"no image":  func() ([]string, error) { return cfg.RunArgs(h, ok, "", "/d", nil) },
		"bad mount": func() ([]string, error) { return cfg.RunArgs(h, ok, "img", "/d", []Mount{{Source: "/a,b", Target: "/c"}}) },
		"bad env":   func() ([]string, error) { j := ok; j.Env = []string{"A=secret"}; return cfg.RunArgs(h, j, "img", "/d", nil) },
	}
	for name, f := range cases {
		if _, err := f(); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: error carries the value: %v", name, err)
		}
	}
}

func TestRsync(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	h.Exec = []string{"docker", "--context", "build 1"}
	to, err := cfg.RsyncTo(h, "j1", "/work/wt/repo/")
	if err != nil {
		t.Fatal(err)
	}
	want := "rsync -rlpt --compress --delete --mkpath --exclude=/.git --exclude=node_modules/ --exclude=.venv/ --filter=:- .gitignore" +
		" --rsh=docker --context 'build 1' run --rm -i --network none --user 1000:1000 --mount type=bind,src=/var/lib/fleet/jobs,dst=/var/lib/fleet/jobs --entrypoint= fleet-agent:1" +
		" /work/wt/repo/ env:/var/lib/fleet/jobs/j1/src/"
	if s := strings.Join(to, " "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	if slices.Contains(to, "-c") || slices.Contains(to, "--checksum") {
		t.Error("checksum is on")
	}
	from, err := cfg.RsyncFrom(h, "j1", "/work/out")
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(from, " "); !strings.HasSuffix(s, "env:/var/lib/fleet/jobs/j1/artifacts/ /work/out/") || !strings.Contains(s, "dst=/var/lib/fleet/jobs/j1,readonly") {
		t.Errorf("from %s", s)
	}
	if _, err := cfg.RsyncTo(h, "j1", ""); err == nil {
		t.Error("no worktree accepted")
	}
	if _, err := cfg.RsyncFrom(h, "j1", ""); err == nil {
		t.Error("no dest accepted")
	}
	if _, err := (Config{}).RsyncTo(h, "j1", "/w"); err == nil {
		t.Error("no helper image accepted")
	}
	if _, err := cfg.RsyncFrom(h, "", "/w"); err == nil {
		t.Error("empty id accepted")
	}
}

func TestRshQuote(t *testing.T) {
	for in, want := range map[string]string{"a": "a", "": "''", "a b": "'a b'", "it's": "'it''s'", `x"y`: `'x"y'`} {
		if got := rshQuote(in); got != want {
			t.Errorf("rshQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestEnvFileAndCleanup(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	env, err := cfg.EnvFileArgs(h, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(env, " "); !strings.Contains(s, "run --rm -i --network none") || !strings.HasSuffix(s, "sh /dev/shm/fleet/j1.env") || !strings.Contains(s, "umask 077") {
		t.Errorf("env %s", s)
	}
	cl, err := cfg.CleanupArgs(h, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if len(cl) != 2 || strings.Join(cl[0], " ") != "docker --context build-1 rm -f fleet-job-j1" ||
		!strings.HasSuffix(strings.Join(cl[1], " "), "rm -rf -- /var/lib/fleet/jobs/j1 /dev/shm/fleet/j1.env") {
		t.Errorf("cleanup %q", cl)
	}
	if _, err := cfg.CleanupArgs(h, "a/b"); err == nil {
		t.Error("bad id accepted")
	}
	if _, err := cfg.EnvFileArgs(Host{}, "j1"); err == nil {
		t.Error("no exec accepted")
	}
	if s := strings.Join(WaitArgs(h, "j1"), " "); s != "docker --context build-1 wait fleet-job-j1" {
		t.Errorf("wait %s", s)
	}
}

func TestOrphans(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	scan := OrphanScanArgs(h)
	if !slices.Contains(scan, "label=fleet.job") || scan[len(scan)-1] != scanFormat {
		t.Errorf("scan %q", scan)
	}
	out := "c1\tfleet-job-a\ta\ttask-1\tagent-01\trunning\n\nc2\tfleet-job-b\tb\ttask-2\tagent-02\texited\r\n"
	all, err := ParseContainers(out)
	if err != nil || len(all) != 2 || all[1] != (Container{ID: "c2", Name: "fleet-job-b", Job: "b", Task: "task-2", Agent: "agent-02", State: "exited"}) {
		t.Fatalf("parse %+v %v", all, err)
	}
	orph, err := ParseOrphans(out, map[string]bool{"a": true})
	if err != nil || len(orph) != 1 || orph[0].Job != "b" {
		t.Errorf("orphans %+v %v", orph, err)
	}
	if _, err := ParseOrphans("c1\tonly-two", nil); err == nil {
		t.Error("short line accepted")
	}
	if cs, err := ParseContainers(""); err != nil || cs != nil {
		t.Errorf("empty %v %v", cs, err)
	}
}
