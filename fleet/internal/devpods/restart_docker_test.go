package devpods

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Go runs the tests of a package by the names of their files: this one is
// after the other docker tests.

// diskHunt looks for the needles that it reads, up to a line END, in the files
// that changed since a time. It prints their numbers alone, and is itself in no
// file of docker's. It stays on the disk's own filesystem, so a container's
// merged is left out (its upper layer is looked at), and leaves out the layers
// that are older than the test. After its time it says where it stood, and ends.
const diskHunt = `
import os, signal, sys
at = "its input"
def late(*_):
    os.write(1, ("\nSTUCK at " + at + "\n").encode("utf-8", "replace"))
    os._exit(3)
signal.signal(signal.SIGALRM, late)
signal.alarm(int(sys.argv[2]))
need = [l.strip().encode() for l in iter(sys.stdin.readline, "END\n") if l.strip()]
since, seen, root = float(sys.argv[1]), 0, "/disk"
disk = os.lstat(root).st_dev
for d, ds, fs in os.walk(root):
    at = d
    layers = os.path.basename(d) in ("overlay2", "snapshots")
    keep = []
    for x in ds:
        try: s = os.lstat(os.path.join(d, x))
        except OSError: continue
        if s.st_dev == disk and not (layers and max(s.st_mtime, s.st_ctime) < since): keep.append(x)
    ds[:] = keep
    for f in fs:
        p = os.path.join(d, f)
        try:
            is_ = os.lstat(p)
            if (is_.st_mode & 0o170000) != 0o100000 or is_.st_dev != disk or max(is_.st_mtime, is_.st_ctime) < since: continue
            at = p
            seen += 1
            tail = b""
            with open(p, "rb") as x:
                while True:
                    b = x.read(8 << 20)
                    if not b: break
                    b = tail + b
                    for i, n in enumerate(need):
                        if n in b: print("FOUND", i, p, flush=True)
                    tail = b[-64:]
        except OSError: pass
print("looked at", seen, flush=True)
`

// onDisk hunts for values in all that docker keeps on its machine, as root. A
// value that id's chat has in a file is the control. what names each value.
func (r *attackRig) onDisk(when, id string, since time.Time, what map[string]string) {
	r.Helper()
	control := madeUpValue()
	r.as(id, "printf %s "+control+" > work/planted; sync")
	defer r.as(id, "rm -f work/planted")
	values := []string{control}
	for v := range what {
		values = append(values, v)
	}
	var needles []string
	for _, v := range values {
		needles = append(needles, forms(v)...)
	}
	b, err := r.pods.docker(r.soon(), nil, "info", "-f", "{{.DockerRootDir}}")
	if err != nil {
		r.Fatal(err)
	}
	found, looked := map[int]string{}, 0
	for _, root := range []string{strings.TrimSpace(string(b)), "/var/lib/containerd"} { // newer dockers have the layers there
		// The hunt ends itself before the limit: a docker run that is killed leaves its container.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		hunter := fmt.Sprintf("devpods-test-hunt-%d", time.Now().UnixNano())
		out, err := r.pods.docker(ctx, strings.NewReader(strings.Join(needles, "\n")+"\nEND\n"), "run", "--rm", "-i", "--name", hunter, "--privileged", "--user", "0", "--network", "none", "--log-driver", "none",
			"--mount", "type=bind,src="+root+",dst=/disk,readonly", "--entrypoint", "python3", r.pods.Image, "-c", diskHunt, strconv.FormatInt(since.Unix(), 10), "45")
		late := ctx.Err() != nil || strings.Contains(string(out), "STUCK at")
		cancel()
		if late {
			_, _ = r.pods.docker(r.soon(), nil, "rm", "-f", hunter)
			r.Errorf("%s: the hunt in %s did not end: %.600s %v", when, root, out, err)
			continue
		}
		if err != nil {
			r.Logf("%s: %s is not looked at: %v", when, root, err)
			continue
		}
		looked++
		for l := range strings.Lines(string(out)) {
			var i int
			var p string
			if n, _ := fmt.Sscanf(l, "FOUND %d %s", &i, &p); n == 2 {
				found[i/len(forms(control))] = root + strings.TrimPrefix(p, "/disk")
			}
		}
		r.Logf("%s: %s: %s", when, root, out[strings.LastIndex(strings.TrimSpace(string(out)), "\n")+1:])
	}
	if _, ok := found[0]; !ok || looked == 0 {
		r.Errorf("%s: CONTROL FAILED: a value in a chat's file was not found on the disk; it proves nothing", when)
	}
	for i, p := range found {
		if i > 0 {
			r.Errorf("%s: %s is on the disk: %s", when, what[values[i]], p)
		}
	}
}

func TestDockerHostRestarts(t *testing.T) {
	// The containers are made with --rm: stopped is removed, and docker restart
	// is all that starts one anew. It is the last of all.
	for _, how := range [][]string{{"stop", "-t", "1"}, {"rm", "-f", "-v"}, {"restart", "-t", "1"}} {
		t.Run(how[0], func(t *testing.T) { hostRestarts(t, how) })
	}
}

func hostRestarts(t *testing.T, how []string) {
	r := newHeavyRig(t, 2)
	since := time.Now().Add(-time.Minute)
	people := []string{"ann", "bob"}
	ids, what := []string{}, map[string]string{}
	client, saved := map[string]*hands{}, map[string]backup{}
	for _, owner := range people {
		id := r.open(owner, "run: "+makeWork)
		h := r.hand(id, owner, madeUpValue(), false)
		defer h.off()
		for k, v := range h.value {
			what[v] = owner + "'s " + k
		}
		ids, client[id] = append(ids, id), h
	}
	ann, bob := ids[0], ids[1]
	r.answers(ids, 1, mostWait)
	for _, id := range ids {
		first := r.backup(id, "")
		if got := r.say(id, countAll, 2, mostWait); strings.Contains(got, " 0") {
			t.Fatalf("not given: %q", got)
		}
		saved[id], _ = r.keepBackup(id, first)
	}
	r.onDisk("while they run", ann, since, what)

	// bob is in a turn as the machine goes; ann writes after it.
	next := `run: sleep 15; cat r/one r/two; echo "github $(gh auth token 2>&1 | wc -c)"`
	r.send(bob, next)
	r.within(mostWait, "bob's turn runs", func() bool { c, _ := r.chats.Get(bob); return c.Turn != nil && c.Turn.Live })
	broke := time.Now()
	if out, err := r.pods.docker(r.soon(), nil, append(slices.Clone(how), name("ann"), name("bob"))...); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	r.send(ann, next)

	told, back := map[string]string{}, map[string]bool{}
	answered := func(id string) bool {
		ms, _, _ := r.chats.Messages(id, 0)
		n := 0
		for _, m := range ms {
			if m.Role == fleetapi.TurnAssistant {
				n++
			}
		}
		return n >= 3
	}
	r.within(mostWait, "both are answered", func() bool {
		all := true
		for i, id := range ids {
			if answered(id) {
				continue
			}
			all = false
			status, _, why := r.chats.Status(id)
			if now := status + ": " + why; told[id] != now {
				told[id] = now
				t.Logf("%s after %v: %s", people[i], time.Since(broke).Round(100*time.Millisecond), now)
			}
			if r.chats.PodState(id).State == api.Lost {
				if !strings.Contains(why, "backup") {
					continue // the next look at its status
				}
				if err := r.giveBack(id, saved[id]); err == nil {
					back[id] = true
				} else if !errors.Is(err, agentchat.ErrNotGone) {
					t.Fatal(err)
				}
			}
		}
		return all
	})
	text, _ := r.answers(ids, 3, time.Second)
	for i, id := range ids {
		t.Logf("%s was answered %v after the break, from the backup: %v", people[i], time.Since(broke).Round(time.Second), back[id])
		if !back[id] {
			t.Errorf("%s was never told that the devpod is gone", people[i])
		}
		if !strings.Contains(text[id], "one\ntwo\n") || strings.Contains(text[id], "login of 0") || strings.Contains(text[id], "could not answer") {
			t.Errorf("%s came back with %q", people[i], text[id])
		}
		if n := client[id].asks()["github"]; n != 2 {
			t.Errorf("%s was asked for github %d times, not once before and once after", people[i], n)
		}
	}
	r.onDisk("after it", ann, since, what)
}
