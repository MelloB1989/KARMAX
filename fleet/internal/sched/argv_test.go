package sched

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var cfg = Config{Image: "fleet-agent:1", User: "1000:1000", Network: "bridge", EnvAllow: []string{"CI", "GOFLAGS"}}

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
	want := "docker --context build-1 run -d --init --name fleet-job-j1" +
		" --label fleet.job=j1 --label fleet.task=task-1 --label fleet.agent=agent-03" +
		" --cpus 2.5 --memory 4096m --memory-swap 4096m --network bridge --user 1000:1000" +
		" --mount type=bind,src=/var/lib/fleet/jobs/j1,dst=/job --workdir /job/src" +
		" --mount type=bind,src=/var/lib/fleet/jobs/j1/cache/go,dst=/cache/gomod -e GOMODCACHE=/cache/gomod" +
		" --mount type=bind,src=/x,dst=/y,readonly" +
		" -e CI --mount type=bind,src=/dev/shm/fleet/j1.env,dst=/run/fleet/env,readonly" +
		" -e TINI_KILL_PROCESS_GROUP=1 -e FLEET_JOB=j1 -e FLEET_ARTIFACTS=/job/artifacts -e FLEET_CACHE_OK=/job/cache-ok" +
		" fleet-agent:1 sh -c " + jobWrapper + " fleet-job go test ./..."
	if s := strings.Join(got, " "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	for _, a := range got {
		if a == "--rm" || strings.HasPrefix(a, "--env-file") {
			t.Errorf("%s in %v", a, got)
		}
	}

	bare := Job{ID: "j2", Cmd: []string{"true"}}
	got, err = Config{}.RunArgs(h, bare, "img", "/d", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--cpus", "--memory", "--network", "--user"} {
		if slices.Contains(got, flag) {
			t.Errorf("unexpected %s in %v", flag, got)
		}
	}
	if strings.Contains(strings.Join(got, " "), "dst="+EnvMount) {
		t.Errorf("env file mounted without secrets: %v", got)
	}
}

func TestRunArgsErrors(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	ok := Job{ID: "j1", Cmd: []string{"true"}}
	cases := map[string]func() ([]string, error){
		"no exec":  func() ([]string, error) { return cfg.RunArgs(Host{Name: "x"}, ok, "img", "/d", nil) },
		"bad id":   func() ([]string, error) { j := ok; j.ID = "../etc"; return cfg.RunArgs(h, j, "img", "/d", nil) },
		"no cmd":   func() ([]string, error) { j := ok; j.Cmd = nil; return cfg.RunArgs(h, j, "img", "/d", nil) },
		"no image": func() ([]string, error) { return cfg.RunArgs(h, ok, "", "/d", nil) },
		"bad mount": func() ([]string, error) {
			return cfg.RunArgs(h, ok, "img", "/d", []Mount{{Source: "/a,b", Target: "/c"}})
		},
		"bad env": func() ([]string, error) {
			j := ok
			j.Env = []string{"A=secret"}
			return cfg.RunArgs(h, j, "img", "/d", nil)
		},
		"env not allowed": func() ([]string, error) {
			j := ok
			j.Env = []string{"AWS_SECRET_ACCESS_KEY"}
			return cfg.RunArgs(h, j, "img", "/d", nil)
		},
		"no allowlist": func() ([]string, error) {
			j := ok
			j.Env = []string{"CI"}
			return Config{}.RunArgs(h, j, "img", "/d", nil)
		},
		"tab in task": func() ([]string, error) { j := ok; j.Task = "t\tx"; return cfg.RunArgs(h, j, "img", "/d", nil) },
		"newline in agent": func() ([]string, error) {
			j := ok
			j.Agent = "agent-01\nc9\tfleet-job-x"
			return cfg.RunArgs(h, j, "img", "/d", nil)
		},
	}
	for name, f := range cases {
		if _, err := f(); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: error carries the value: %v", name, err)
		}
	}
	j := ok
	j.Env = []string{"AWS_SECRET_ACCESS_KEY"}
	if _, err := cfg.RunArgs(h, j, "img", "/d", nil); err == nil || !strings.Contains(err.Error(), "AWS_SECRET_ACCESS_KEY") {
		t.Errorf("not allowed error should name the variable: %v", err)
	}
}

func TestEnvFileBody(t *testing.T) {
	b, err := EnvFileBody(map[string]string{"B": "it's $HOME `x`\nline2", "A": ""})
	if err != nil {
		t.Fatal(err)
	}
	if want := "A=''\nB='it'\\''s $HOME `x`\nline2'\n"; string(b) != want {
		t.Errorf("got %q, want %q", b, want)
	}
	for _, bad := range []map[string]string{{"A=B": "secret"}, {"1A": "secret"}, {"A": "sec\x00ret"}} {
		if _, err := EnvFileBody(bad); err == nil {
			t.Errorf("%q accepted", bad)
		} else if strings.Contains(err.Error(), "secret") {
			t.Errorf("error carries the value: %v", err)
		}
	}
}

// TestJobWrapper runs the wrapper for real, with its paths moved to a temp dir.
func TestJobWrapper(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	envPath, exitPath := filepath.Join(dir, "env"), filepath.Join(dir, "exit")
	script := strings.ReplaceAll(strings.ReplaceAll(jobWrapper, EnvMount, envPath), JobExit, exitPath)
	body, err := EnvFileBody(map[string]string{"TOKEN": "a b'c$d", "OTHER": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(sh, "-c", script, "fleet-job", "sh", "-c", `printf '%s|' "$TOKEN" "$1"; env | grep -c '^OTHER=x$'; exit 7`, "x", "arg 1").Output()
	if code := exitCode(err); code != 7 {
		t.Fatalf("exit %d (%v), output %q", code, err, out)
	}
	if string(out) != "a b'c$d|arg 1|1\n" {
		t.Errorf("output %q", out)
	}
	if b, _ := os.ReadFile(exitPath); string(b) != "7\n" {
		t.Errorf("exit file %q", b)
	}
	os.Remove(envPath)
	if err := exec.Command(sh, "-c", script, "fleet-job", "true").Run(); err != nil {
		t.Errorf("without an env file: %v", err)
	}
	if b, _ := os.ReadFile(exitPath); string(b) != "0\n" {
		t.Errorf("exit file %q", b)
	}
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

func TestRsync(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	h.Exec = []string{"docker", "--context", "build 1"}
	to, err := cfg.RsyncTo(h, "j1", "/work/wt/repo/")
	if err != nil {
		t.Fatal(err)
	}
	want := "rsync -rlpt --compress --delete" +
		" --rsh=docker --context 'build 1' run --rm -i --network none --user 1000:1000 --mount type=bind,src=/var/lib/fleet/jobs,dst=/var/lib/fleet/jobs --entrypoint= fleet-agent:1 sh -c 'mkdir -p \"$0\" && exec \"$@\"' /var/lib/fleet/jobs/j1/src" +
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
	if s := strings.Join(from, " "); !strings.HasSuffix(s, "env:/var/lib/fleet/jobs/j1/artifacts/ /work/out/") || !strings.Contains(s, "dst=/var/lib/fleet/jobs/j1 ") ||
		!slices.Contains(from, "--safe-links") {
		t.Errorf("from %s", s)
	}
	if slices.ContainsFunc(to, func(a string) bool { return strings.Contains(a, ".gitignore") }) {
		t.Error("rsync reads a rule from the tree")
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

// TestRsyncHere runs RsyncTo, and RsyncFrom's missing-source handling, with a
// local rsync: all of the tree goes, and no file in it is a rule.
func TestRsyncHere(t *testing.T) {
	rsync, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("no rsync")
	}
	src, dst := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		".gitignore":            "*.log\n!keep.log\n/build/\n",
		"main.go":               "package main",
		"a.log":                 "x",
		"keep.log":              "x",
		"build/out":             "x",
		".git/HEAD":             "ref",
		"sub/.git":              "gitdir: ../.git/modules/sub",
		"sub/lib/.git/HEAD":     "ref",
		"sub/lib/x.go":          "package lib",
		"node_modules/a/i.js":   "x",
		"web/node_modules/b.js": "x",
	} {
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "rules")
	os.WriteFile(outside, []byte("*.go\n"), 0o644)
	os.Symlink(outside, filepath.Join(src, "sub", ".gitignore"))
	os.WriteFile(filepath.Join(src, ".rsync-filter"), []byte("- *.go\n"), 0o644)
	os.WriteFile(filepath.Join(src, "sub", ".env.local"), []byte("x"), 0o644)
	argv, err := cfg.RsyncTo(host("build-1", 1, 1, 1), "j1", src)
	if err != nil {
		t.Fatal(err)
	}
	var local []string
	for _, a := range argv[1 : len(argv)-2] {
		if !strings.HasPrefix(a, "--rsh=") {
			local = append(local, a)
		}
	}
	if out, err := exec.Command(rsync, append(local, src+"/", dst+"/")...).CombinedOutput(); err != nil {
		t.Fatalf("rsync: %v %s", err, out)
	}
	var got []string
	filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dst, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(got)
	if s := strings.Join(got, " "); s != ".git/HEAD .gitignore .rsync-filter a.log build/out keep.log main.go node_modules/a/i.js "+
		"sub/.env.local sub/.git sub/.gitignore sub/lib/.git/HEAD sub/lib/x.go web/node_modules/b.js" {
		t.Errorf("shipped %s", s)
	}

	// RsyncFrom's remote shell, minus the helper container, run locally.
	c := cfg
	c.JobRoot = t.TempDir()
	from, err := c.RsyncFrom(host("build-1", 1, 1, 1), "j1", filepath.Join(dst, "out"))
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range from {
		if rsh, ok := strings.CutPrefix(a, "--rsh="); ok {
			_, pre, _ := strings.Cut(rsh, cfg.Image+" ")
			from[i] = "--rsh=" + pre
		}
	}
	if slices.Contains(from, "--mkpath") {
		t.Error("--mkpath: macOS's rsync has none")
	}
	if out, err := exec.Command(rsync, from[1:]...).CombinedOutput(); err != nil {
		t.Errorf("a missing artifacts dir failed: %v %s", err, out)
	}
	// RsyncTo's remote shell makes the job's src dir, as --mkpath did.
	to, err := c.RsyncTo(host("build-1", 1, 1, 1), "j2", src)
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range to {
		if rsh, ok := strings.CutPrefix(a, "--rsh="); ok {
			_, pre, _ := strings.Cut(rsh, cfg.Image+" ")
			to[i] = "--rsh=" + pre
		}
	}
	if out, err := exec.Command(rsync, to[1:]...).CombinedOutput(); err != nil {
		t.Errorf("ship to a new job dir: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(c.JobDir("j2"), "src", "main.go")); err != nil {
		t.Errorf("shipped: %v", err)
	}
	art := filepath.Join(c.JobDir("j1"), "artifacts")
	os.WriteFile(filepath.Join(art, "report.xml"), []byte("ok"), 0o644)
	os.Symlink("/etc/passwd", filepath.Join(art, "leak"))
	if out, err := exec.Command(rsync, from[1:]...).CombinedOutput(); err != nil {
		t.Errorf("fetch: %v %s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "out", "report.xml")); string(b) != "ok" {
		t.Errorf("artifact %q", b)
	}
	if _, err := os.Lstat(filepath.Join(dst, "out", "leak")); err == nil {
		t.Error("an unsafe symlink came back")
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
		!strings.HasSuffix(strings.Join(cl[1], " "), " sh /var/lib/fleet/jobs/j1 /dev/shm/fleet/j1.env") {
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
	ex, err := cfg.ExitArgs(h, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(ex, " "); !strings.HasSuffix(s, "cat /var/lib/fleet/jobs/j1/exit") || !strings.Contains(s, "dst=/var/lib/fleet/jobs/j1,readonly") {
		t.Errorf("exit %s", s)
	}
	if _, err := cfg.ExitArgs(h, "../x"); err == nil {
		t.Error("bad id accepted")
	}
	rec, err := cfg.RecordArgs(h, "j1")
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(rec, " "); !strings.HasSuffix(s, "sh /var/lib/fleet/jobs/j1/exit") || !strings.Contains(s, "dst=/var/lib/fleet/jobs,readonly") {
		t.Errorf("record %s", s)
	}
	if _, err := cfg.RecordArgs(h, "../x"); err == nil {
		t.Error("bad id accepted")
	}
}

func TestOrphans(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	scan := OrphanScanArgs(h)
	if !slices.Contains(scan, "label=fleet.job") || scan[len(scan)-1] != scanFormat {
		t.Errorf("scan %q", scan)
	}
	out := "c1\tfleet-job-a\ta\ttask-1\tagent-01\trunning\t\n\nc2\tfleet-job-b\tb\ttask-2\tagent-02\texited\tf1/build-1\r\n"
	all, err := ParseContainers(out)
	if err != nil || len(all) != 2 || all[1] != (Container{ID: "c2", Name: "fleet-job-b", Job: "b", Task: "task-2", Agent: "agent-02", State: "exited", Owner: "f1/build-1"}) {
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

func TestContainerAlive(t *testing.T) {
	for state, want := range map[string]bool{"running": true, "created": true, "restarting": true, "paused": true,
		"exited": false, "dead": false, "removing": false} {
		if got := (Container{State: state}).Alive(); got != want {
			t.Errorf("%s: alive %v", state, got)
		}
	}
}

// script is the shell part of a helper argv ("sh", "-c", script, "sh", args...), run here.
func script(t *testing.T, argv []string) *exec.Cmd {
	t.Helper()
	i := slices.Index(argv, "-c")
	if i < 1 || argv[i-1] != "sh" {
		t.Fatalf("no sh -c in %q", argv)
	}
	return exec.Command("sh", argv[i:]...)
}

func TestHostFileHelpers(t *testing.T) {
	h := host("build-1", 8, 8000, 1000)
	root := t.TempDir()
	c := Config{Image: "fleet-agent:1", JobRoot: filepath.Join(root, "jobs"), SecretDir: filepath.Join(root, "shm", "fleet")}
	if err := os.MkdirAll(filepath.Join(root, "shm"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(c.JobRoot, "j1", "artifacts", "out"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Cleanup mounts the secret dir's parent, so it works before the dir exists.
	cl, err := c.CleanupArgs(h, "j1")
	if err != nil || !strings.Contains(strings.Join(cl[1], " "), "dst="+filepath.Join(root, "shm")+" ") {
		t.Fatalf("cleanup %q %v", cl, err)
	}

	sd, err := c.SecretDirArgs(h)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := script(t, sd).CombinedOutput(); err != nil {
		t.Fatalf("secret dir: %v %s", err, out)
	}
	if fi, err := os.Stat(c.SecretDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("secret dir: %v %v", fi, err)
	}
	if err := os.WriteFile(filepath.Join(c.SecretDir, "j2.env"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	ls, err := c.JobFilesArgs(h)
	if err != nil {
		t.Fatal(err)
	}
	out, err := script(t, ls).Output()
	if err != nil {
		t.Fatal(err)
	}
	if ids := ParseJobFiles(string(out) + "dir ../x\n"); !slices.Equal(ids, []string{"j1", "j2"}) {
		t.Errorf("job files %q from %q", ids, out)
	}

	fa, err := c.FetchArgs(h, "j1")
	if err != nil || !strings.Contains(strings.Join(fa, " "), "readonly") {
		t.Fatalf("fetch %q %v", fa, err)
	}
	if out, err := script(t, fa).Output(); err != nil || len(out) == 0 {
		t.Errorf("fetch tar: %d bytes, %v", len(out), err)
	}
	none, _ := c.FetchArgs(h, "j9")
	if out, err := script(t, none).Output(); err != nil || len(out) == 0 {
		t.Errorf("fetch of a job with no artifacts: %d bytes, %v", len(out), err)
	}

	if s := strings.Join(InspectArgs(h, "j1"), " "); !strings.HasSuffix(s, "inspect --type container -f {{.State.Status}} {{.State.ExitCode}} fleet-job-j1") {
		t.Errorf("inspect %s", s)
	}
	if st, code, err := ParseInspect("exited 3\n"); st != "exited" || code != 3 || err != nil {
		t.Errorf("parse inspect: %s %d %v", st, code, err)
	}
	if _, _, err := ParseInspect("garbage"); err == nil {
		t.Error("bad inspect output taken")
	}
}

// A job's module cache is read-only, and its links and hard links lead to what must stay as it is.
func TestCleanupRemovesAReadOnlyModuleCacheAndNothingElse(t *testing.T) {
	root := t.TempDir()
	c := Config{Image: "fleet-agent:1", JobRoot: filepath.Join(root, "jobs"), SecretDir: filepath.Join(root, "shm", "fleet")}
	outside := filepath.Join(root, "outside")
	mod := filepath.Join(c.JobRoot, "j1", "cache", "gomod", "example.com@v1", "pkg")
	other := filepath.Join(c.JobRoot, "j2")
	for _, d := range []string{outside, mod, filepath.Join(mod, "shut"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	kept := filepath.Join(outside, "kept.go")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(kept, []byte("package kept"), 0o444))
	must(os.WriteFile(filepath.Join(mod, "a.go"), []byte("package a"), 0o444))
	must(os.WriteFile(filepath.Join(mod, "shut", "b.go"), nil, 0o444))
	must(os.Link(kept, filepath.Join(mod, "hard.go")))
	must(os.Symlink(outside, filepath.Join(mod, "dir")))
	must(os.Symlink(kept, filepath.Join(mod, "file")))
	must(os.Symlink(outside, filepath.Join(c.JobRoot, "j3")))
	must(os.Chmod(filepath.Join(mod, "shut"), 0))
	for _, d := range []string{mod, filepath.Dir(mod), outside} {
		must(os.Chmod(d, 0o555))
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o755) })
	for _, id := range []string{"j1", "j3"} {
		cl, err := c.CleanupArgs(host("build-1", 8, 8000, 1000), id)
		must(err)
		if out, err := script(t, cl[1]).CombinedOutput(); err != nil || len(out) != 0 {
			t.Errorf("%s: %v %s", id, err, out)
		}
		if _, err := os.Lstat(c.JobDir(id)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there: %v", id, err)
		}
	}
	for p, want := range map[string]fs.FileMode{outside: 0o555, kept: 0o444, other: 0o755} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want mode %o", p, fi, err, want)
		}
	}
}

// What cannot be removed is an error that says why.
func TestCleanupSaysWhatItCannotRemove(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may remove anything")
	}
	root := t.TempDir()
	c := Config{Image: "fleet-agent:1", JobRoot: filepath.Join(root, "jobs"), SecretDir: filepath.Join(root, "shm", "fleet")}
	if err := os.MkdirAll(c.JobDir("j1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(c.JobRoot, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(c.JobRoot, 0o755) })
	cl, err := c.CleanupArgs(host("build-1", 8, 8000, 1000), "j1")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := script(t, cl[1]).CombinedOutput(); err == nil || !strings.Contains(string(out), "Permission denied") {
		t.Errorf("%v %s", err, out)
	}
}
