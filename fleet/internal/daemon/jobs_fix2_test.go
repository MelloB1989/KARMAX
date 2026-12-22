package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

func TestUntarRefusesALinkThatResolvesOutThroughAnother(t *testing.T) {
	t.Parallel()
	for name, es := range map[string][]entry{
		"through an earlier link": {{name: "a/b/c", typ: tar.TypeDir}, {name: "a/b/c/up", link: "../../..", typ: tar.TypeSymlink},
			{name: "x", link: "a/b/c/up/../../../../.ssh/id_rsa", typ: tar.TypeSymlink}},
		"a loop": {{name: "p", link: "q", typ: tar.TypeSymlink}, {name: "q", link: "p", typ: tar.TypeSymlink}},
	} {
		if _, err := untar(bytes.NewReader(tarOf(t, es...)), t.TempDir(), untarLimits{}); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok := []entry{{name: "a/b/c", typ: tar.TypeDir}, {name: "a/b/c/up", link: "../../..", typ: tar.TypeSymlink},
		{name: "x", link: "a/b/c/up/a/b", typ: tar.TypeSymlink}, {name: "dangling", link: "no/such/../file", typ: tar.TypeSymlink}}
	if _, err := untar(bytes.NewReader(tarOf(t, ok...)), t.TempDir(), untarLimits{}); err != nil {
		t.Errorf("links that stay inside: %v", err)
	}
}

func TestUntarKeepsBackDeniedNamesAndGitDirs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	u, err := untar(bytes.NewReader(tarOf(t, entry{name: "main.go", typ: tar.TypeReg, body: "package main"},
		entry{name: "sub/.git/config", typ: tar.TypeReg, body: "[core]"}, entry{name: ".aws/credentials", typ: tar.TypeReg, body: "k"},
		entry{name: "safe.txt", link: ".npmrc", typ: tar.TypeLink}, entry{name: ".npmrc", typ: tar.TypeReg, body: "token"})),
		dir, untarLimits{Deny: config.DefaultShipDeny})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(u.Skipped, " "); got != ".aws/credentials safe.txt .npmrc" {
		t.Errorf("skipped %q", got)
	}
	for _, p := range []string{"sub/.git", ".aws", "safe.txt", ".npmrc"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s unpacked: %v", p, err)
		}
	}
}

func TestUnpackBoundsWhatFollowsTheTarsEnd(t *testing.T) {
	t.Parallel()
	body := append(tarOf(t, entry{name: "a", typ: tar.TypeReg, body: "x"}), make([]byte, 2*maxTarTrail)...)
	pack := func(w io.Writer) (target.Result, error) { _, err := w.Write(body); return target.Result{}, err }
	if _, err := unpack(t.TempDir(), untarLimits{}, pack); err == nil || !strings.Contains(err.Error(), "follow the tar's end") {
		t.Errorf("an endless trailer: %v", err)
	}
}

func TestAFailedFetchKeepsNothingAndATaskKeepsItsQuota(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) { c.Compute.MaxTaskArtifacts = 100 })
	hosts.files = map[string]string{"out/part.bin": "half"}
	hosts.fetchErr = errors.New("past 100 bytes")
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make", Artifacts: []string{"out/**"}}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	if _, err := os.Stat(filepath.Join(f.artifactDir("", "T1"), j.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed fetch left its files: %v", err)
	}
	if as, _ := f.ArtifactList("", "T1"); len(as) != 0 {
		t.Errorf("recorded %+v", as)
	}

	hosts.fetchErr = nil
	if _, err := f.PutArtifact(context.Background(), "agent-03", "a.txt", "", strings.NewReader(strings.Repeat("x", 60)), t0); err != nil {
		t.Fatal(err)
	}
	j = submit(t, f, fleetapi.JobRequest{Cmd: "make", Artifacts: []string{"out/**"}}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Minute))
	f.sched.wg.Wait()
	if hosts.fetchMax != 40 {
		t.Errorf("fetch allowed %d bytes, want the 40 left", hosts.fetchMax)
	}
	if _, err := f.PutArtifact(context.Background(), "agent-03", "b.txt", "", strings.NewReader(strings.Repeat("x", 50)), t0); err == nil {
		t.Error("an upload past the task's quota was taken")
	}
	if _, err := f.PutArtifact(context.Background(), "agent-03", "c.txt", "", strings.NewReader(strings.Repeat("x", 36)), t0); err != nil {
		t.Fatal(err)
	}
	fetches := hosts.did("fetch ")
	submit(t, f, fleetapi.JobRequest{Cmd: "make", Artifacts: []string{"out/**"}}, t0)
	f.tickJobs(context.Background(), t0.Add(2*time.Minute))
	f.sched.wg.Wait()
	if hosts.did("fetch ") != fetches {
		t.Error("a task at its quota fetched again")
	}
}

func TestAJobLogPastItsCapKeepsItsTailAndItsOffsets(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, func(c *config.Config) { c.Compute.MaxJobLog = 100 })
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	os.MkdirAll(filepath.Dir(f.jobLogPath(j.ID)), 0o755)
	lw, err := openJobLog(f.jobLogPath(j.ID), 100)
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for i := range 25 {
		line := strings.Repeat(string(rune('a'+i)), 9) + "\n"
		all.WriteString(line)
		io.WriteString(lw, line)
	}
	lw.Close()
	if st, _ := os.Stat(f.jobLogPath(j.ID)); st.Size() > 100 {
		t.Errorf("the stored log is %d bytes", st.Size())
	}
	text, next, err := f.JobLog(j.ID, "", 0)
	if err != nil || next != 250 || !strings.HasPrefix(text, "[fleet: ") || !strings.HasSuffix(text, all.String()[200:]) {
		t.Errorf("from 0: %q %d %v", text, next, err)
	}
	if text, next, _ := f.JobLog(j.ID, "", 240); text != all.String()[240:] || next != 250 {
		t.Errorf("from 240: %q %d", text, next)
	}
	// A followed container's log starts afresh.
	lw, _ = openJobLog(f.jobLogPath(j.ID), 100)
	io.WriteString(lw, "again\n")
	lw.Close()
	if text, next, _ := f.JobLog(j.ID, "", 0); text != "again\n" || next != 6 {
		t.Errorf("afresh: %q %d", text, next)
	}
}

func TestTheRedactWriterCatchesASecretHoweverItIsWritten(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	const pass = "p@ss/w0rd+x?y"
	putSecret(t, f, "npm", apiKey)
	putSecret(t, f, "db", pass)
	red, err := f.secretRedactor()
	if err != nil {
		t.Fatal(err)
	}
	var forms []string
	for _, v := range []string{apiKey, pass} {
		forms = append(forms, v, base64.RawStdEncoding.EncodeToString([]byte(v)), base64.RawURLEncoding.EncodeToString([]byte(v)),
			url.QueryEscape(v), url.PathEscape(v))
	}
	pad := strings.Repeat("x", 64<<10-5)
	for name, in := range map[string]string{
		"plain":          "token " + apiKey + " ok\n",
		"no newline":     "token " + apiKey,
		"across 64 KiB":  pad + apiKey + "\n",
		"base64":         "auth " + base64.StdEncoding.EncodeToString([]byte(pass)) + "\n",
		"base64 url":     "auth " + base64.URLEncoding.EncodeToString([]byte(pass)) + "\n",
		"query escaped":  "?t=" + url.QueryEscape(pass) + "&u=1\n",
		"path escaped":   "/v1/" + url.PathEscape(pass) + "/x\n",
		"twice adjacent": apiKey + apiKey,
	} {
		for _, step := range []int{1, 3, 7, 4096, len(in)} {
			var out bytes.Buffer
			rw := &redactWriter{w: &out, r: red}
			for i := 0; i < len(in); i += step {
				rw.Write([]byte(in[i:min(i+step, len(in))]))
			}
			rw.Flush()
			got := out.String()
			leaked := slices.ContainsFunc(forms, func(v string) bool { return strings.Contains(got, v) })
			if leaked || !strings.Contains(got, "[secret:") {
				t.Errorf("%s in steps of %d: %q", name, step, clip(got, 200))
			}
		}
	}
	var out bytes.Buffer
	rw := &redactWriter{w: &out, r: red}
	rw.Write([]byte(pad + "tail"))
	rw.Flush()
	if out.String() != pad+"tail" {
		t.Error("the writer changed a log with no secret in it")
	}
}

func TestAJobWhoseSecretsCannotBeReadDoesNotStart(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	if err := f.db.PutSecret("broken", []byte("not sealed"), t0); err != nil {
		t.Fatal(err)
	}
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	got := jobState(t, f, j.ID)
	if got.State != ledger.JobFailed || !strings.Contains(got.Error, "redact") || hosts.did("ship "+j.ID) != 0 {
		t.Errorf("job %+v, calls %v", got, hosts.calls)
	}
}

func TestAJobsCommandIsRedactedWhereverItIsShown(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	putSecret(t, f, "npm", apiKey)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "NPM_TOKEN=" + apiKey + " npm publish"}, t0)
	info, _ := f.JobInfo(j.ID)
	board, _ := f.JobBoard(fleetapi.JobQuery{})
	if strings.Contains(info.Cmd, apiKey) || len(board.Jobs) != 1 || strings.Contains(board.Jobs[0].Cmd, apiKey) ||
		!strings.Contains(info.Cmd, "[secret:npm]") {
		t.Errorf("info %q, board %+v", info.Cmd, board.Jobs)
	}
	evs, _ := f.db.Events("agent-03", time.Time{})
	for _, e := range evs {
		if strings.Contains(e.Detail, apiKey) {
			t.Errorf("event %s holds the secret", e.Kind)
		}
	}
}

func TestAJobsLogListsWhatTheDenyListKeptBack(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) { c.Compute.ShipDeny = config.DefaultShipDeny })
	os.WriteFile(filepath.Join(hosts.src, ".npmrc"), []byte("//registry/:_authToken=secret-value"), 0o600)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	text, _, _ := f.JobLog(j.ID, "", 0)
	if !strings.Contains(text, "not shipped (compute.ship_deny): .npmrc\n") || strings.Contains(text, "secret-value") {
		t.Errorf("log %q", text)
	}
}

func TestThePackResolvesItsRootsAndHonoursFLEET_WORK(t *testing.T) {
	// Not parallel: t.Setenv.
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("no tar here")
	}
	real := t.TempDir()
	os.MkdirAll(filepath.Join(real, "wt", "shop"), 0o755)
	os.WriteFile(filepath.Join(real, "wt", "shop", "main.go"), []byte("package main"), 0o644)
	linked := filepath.Join(t.TempDir(), "desk")
	os.Symlink(real, linked)
	pack := func(dir string, roots ...string) error {
		_, err := unpack(t.TempDir(), untarLimits{}, packLocal(context.Background(), packArgs(dir, roots)))
		return err
	}
	if err := pack(filepath.Join(real, "wt", "shop"), filepath.Join(linked, "wt")); err != nil {
		t.Errorf("a root behind a symlink: %v", err)
	}
	t.Setenv("FLEET_WORK", linked)
	if err := pack(filepath.Join(real, "wt", "shop"), "/work/wt"); err != nil {
		t.Errorf("/work/wt as $FLEET_WORK/wt: %v", err)
	}
	if err := pack(real, "/work/wt"); err == nil || !strings.Contains(err.Error(), "not inside") {
		t.Errorf("the desk itself packed: %v", err)
	}
}
