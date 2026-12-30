package devpods

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// What ends or breaks under a person's chats: the idle time, the pipe, the
// client, the machine. Each test logs what the chat was told, and when.

// within is until with a limit of its own.
func (r *podRig) within(most time.Duration, what string, is func() bool) time.Duration {
	r.Helper()
	began := time.Now()
	for !is() {
		if time.Since(began) > most {
			r.Fatalf("it never came to this in %v: %s", most, what)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return time.Since(began).Round(100 * time.Millisecond)
}

// say sends a message and gives the nth answer.
func (r *podRig) say(id, text string, n int, most time.Duration) string {
	r.Helper()
	r.send(id, "run: "+text)
	got, _ := r.answers([]string{id}, n, most)
	return got[id]
}

type backup struct {
	session string
	file    []byte
}

// keepBackup is the person's client: it has the chat's newest backup.
func (r *podRig) keepBackup(id, not string) (backup, string) {
	r.Helper()
	sum := r.backup(id, not)
	file, session := r.saved(id)
	b, err := os.ReadFile(file)
	if err != nil {
		r.Fatal(err)
	}
	return backup{session, b}, sum
}

func (r *podRig) giveBack(id string, b backup) error {
	file := filepath.Join(r.TempDir(), "back")
	if err := os.WriteFile(file, b.file, 0o600); err != nil {
		return err
	}
	return r.chats.PodRestore(id, b.session, file, time.Now())
}

const makeWork = `git init -q -b main r; cd r; git config user.name ann; git config user.email ann@example.com; echo one > one; git add one; git commit -qm one; echo two > two; echo made`

// gwsToo puts the stand-in behind devpod-link's gws, as useAll does.
const gwsToo = `mkdir -p "$HOME/bin"; printf '#!/bin/sh\necho "$GOOGLE_WORKSPACE_CLI_TOKEN"\n' > "$HOME/bin/gws"; chmod 700 "$HOME/bin/gws"; export PATH="/usr/local/bin:$HOME/bin:/usr/bin:/bin"; `

// countAll uses the three and leaves nothing of them in a file: only how long each was.
const countAll = gwsToo + `echo "github $(gh auth token 2>/dev/null | wc -c) aws $(aws configure export-credentials --profile dev 2>/dev/null | wc -c) google $(gws drive files list 2>/dev/null | wc -c)"`

// sharedNow counts what the chats see as given for github: one more than was
// answered while the broker still has it for the person's other chats.
func (r *podRig) sharedNow(ids ...string) (n int) {
	for _, id := range ids {
		for _, rec := range r.pods.Broker.Access(id).Record {
			if rec.Kind == api.GitHub && rec.Until != nil {
				n++
			}
		}
	}
	return n
}

func TestDockerIdleEnds(t *testing.T) {
	t.Run("2m", func(t *testing.T) { idleEnds(t, "2m", 2*time.Minute) })
	t.Run("30m", func(t *testing.T) {
		if os.Getenv("DEVPODS_HEAVY_SLOW") != "1" {
			t.Skip("takes 30 real minutes (DEVPODS_HEAVY_SLOW=1, with -timeout 60m)")
		}
		idleEnds(t, "", 30*time.Minute) // what a profile has that says nothing
	})
}

func idleEnds(t *testing.T, set string, idle time.Duration) {
	r := newHeavyRig(t, 2)
	r.idle.Store(set)
	volumes := func() string {
		b, err := r.pods.docker(r.soon(), nil, "volume", "ls", "-q")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	had := volumes()
	a, b := r.open("ann", "run: "+makeWork), r.open("ann", "run: echo hi")
	github := madeUpValue()
	ha, hb := r.hand(a, "ann", github, true), r.hand(b, "ann", github, false)
	r.answers([]string{a, b}, 1, mostWait)
	first := r.backup(a, "")
	r.send(a, "run: "+useAll)
	r.send(b, "run: "+useAll)
	r.answers([]string{a, b}, 2, mostWait)
	last := time.Now()
	saved, _ := r.keepBackup(a, first)
	for _, h := range []*hands{ha, hb} {
		if got := r.as(h.id, "cat work/held.github"); !strings.Contains(got, github) {
			t.Fatalf("it was not given: %.300q", got)
		}
	}
	answered := r.sharedNow(a, b)

	// Its processes as the machine has them, when this runs on the machine.
	top, err := r.pods.docker(r.soon(), nil, "top", name("ann"), "-eo", "pid,args")
	if err != nil {
		t.Fatal(err)
	}
	runs := map[string]string{}
	for l := range strings.Lines(string(top)) {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		if b, err := os.ReadFile("/proc/" + f[0] + "/cmdline"); err == nil && len(b) > 0 && strings.Contains(string(b), "devpod-link") {
			runs[f[0]] = string(b)
		}
	}
	if len(runs) == 0 {
		t.Log("unverified: the devpod's processes cannot be seen from here, so their end is not checked")
	}

	r.within(idle+mostWait, "both chats' devpod is gone", func() bool {
		return r.chats.PodState(a).State == api.Lost && r.chats.PodState(b).State == api.Lost
	})
	took := time.Since(last)
	t.Logf("the container was gone %v after both chats were lost", r.within(30*time.Second, "the container's end", func() bool {
		l, err := r.pods.list(r.soon())
		return err == nil && len(l) == 0
	}))
	t.Logf("idle %v: it was gone %v after the last answer", idle, took.Round(time.Second))
	if took < idle-5*time.Second {
		t.Errorf("it ended before its idle time")
	}
	if l, err := r.pods.list(r.soon()); err != nil || len(l) != 0 {
		t.Errorf("containers are left: %v %v", l, err)
	}
	if now := volumes(); now != had {
		t.Errorf("the volumes were %q and are %q", had, now)
	}
	for pid, was := range runs {
		if b, err := os.ReadFile("/proc/" + pid + "/cmdline"); err == nil && string(b) == was {
			t.Errorf("process %s of it still runs: %q", pid, was)
		}
	}
	if now := r.sharedNow(a, b); now != answered-1 {
		t.Errorf("the broker's record for the other chats: %d entries before, %d after, not one fewer", answered, now)
	}
	ha.off()
	hb.off()
	for _, id := range []string{a, b} {
		if x := r.pods.Broker.Access(id); x.Client || len(x.Offer.Access) != 0 || len(x.Open) != 0 {
			t.Errorf("left with the broker: %+v", x)
		}
	}

	// The next message: a new devpod, the work back, and nothing of the access.
	r.send(a, "run: cat r/one r/two; ls held.* 2>/dev/null | wc -l; gh auth token 2>&1; devpod-link access")
	if err := r.giveBack(a, saved); err != nil {
		t.Fatal(err)
	}
	got, _ := r.answers([]string{a}, 3, mostWait)
	if !strings.Contains(got[a], "one\ntwo\n0\n") || !strings.HasSuffix(strings.TrimSpace(got[a]), "none") {
		t.Errorf("the new devpod, with no client: %q", got[a])
	}
	if strings.Contains(got[a], "[masked]") || strings.Contains(got[a], github) {
		t.Errorf("it has access that nobody gave it: %q", got[a])
	}
	anew := r.hand(a, "ann", madeUpValue(), false)
	defer anew.off()
	r.say(a, useAll, 4, mostWait)
	for what, v := range anew.value {
		file := map[string]string{"github": "github", "aws dev": "aws", "google": "google"}[what]
		if got := r.as(a, "cat work/held."+file); !strings.Contains(got, v) || anew.asks()[what] != 1 {
			t.Errorf("%s was asked for %d times, not once, and gave %.200q", what, anew.asks()[what], got)
		}
	}
}

// cut kills the devpod's end of the pipe, and waits for a new one when wait is true.
func (r *attackRig) cut(owner string, wait bool) {
	r.Helper()
	pid := func() string {
		b, _ := r.pods.docker(r.soon(), nil, "exec", name(owner), "pgrep", "-f", "^devpod-link attach")
		return strings.TrimSpace(string(b))
	}
	was := pid()
	if was == "" {
		r.Fatal("there is no pipe to cut")
	}
	if out, err := r.pods.docker(r.soon(), nil, "exec", "-u", "0", "--privileged", name(owner), "pkill", "-KILL", "-f", "^devpod-link attach"); err != nil {
		r.Fatalf("the pipe was not cut: %s %v", out, err)
	}
	if wait {
		r.Logf("the pipe came back after %v", r.within(mostWait, "a new pipe", func() bool { p := pid(); return p != "" && p != was }))
	}
}

func TestDockerLinkBroken(t *testing.T) {
	r := newHeavyRig(t, 2)
	a := r.open("ann", "run: echo hi")
	h := r.hand(a, "ann", madeUpValue(), false)
	defer func() { h.off() }()
	r.answers([]string{a}, 1, mostWait)
	if got := r.say(a, countAll, 2, mostWait); strings.Contains(got, " 0") || strings.Contains(got, "github 1 ") {
		t.Fatalf("not given: %q", got)
	}
	before := h.asks()

	r.send(a, `run: for i in $(seq 40); do echo $i >> ticks; sleep 0.5; done; `+countAll+`; echo "ticks $(wc -l < ticks)"`)
	r.within(mostWait, "the turn runs", func() bool { return strings.Contains(r.as(a, "cat work/ticks 2>/dev/null"), "3") })
	c, _ := r.chats.Get(a)
	if c.Turn == nil {
		t.Fatal("no turn runs")
	}
	turn := c.Turn.ID
	r.cut("ann", true)
	h.off()
	time.Sleep(3 * time.Second)
	h.on()
	if c, _ := r.chats.Get(a); c.Turn == nil || c.Turn.ID != turn {
		t.Errorf("the turn did not go on: %+v", c.Turn)
	}
	got, _ := r.answers([]string{a}, 3, mostWait)
	if !strings.HasSuffix(got[a], "ticks 40") || strings.Contains(got[a], "google 1\n") || strings.Contains(got[a], "github 0") {
		t.Errorf("after the breaks: %q", got[a])
	}
	if now := h.asks(); fmt.Sprint(now) != fmt.Sprint(before) {
		t.Errorf("asked for before the breaks: %v, and after them: %v", before, now)
	}

	// Taken back while the pipe is cut: the devpod learns it with the next one.
	github := h.value["github"]
	control := holds(r.root("ann", probe, true), github)
	if !control {
		t.Error("CONTROL FAILED: the devpod's memory does not have the value that it holds; the hunt below proves nothing")
	}
	r.cut("ann", false)
	how := r.pods.Broker.Wipe(a)
	t.Logf("taken back with the pipe cut: %q", how)
	r.within(mostWait, "the devpod has none of it", func() bool { return !holds(r.root("ann", probe, true), github) })
	h.off() // nobody can give it again
	if got := r.as(a, "devpod-link get github"); strings.Contains(got, github) {
		t.Error("it is given out after it was taken back")
	}
	r.cut("ann", true)
	if got := r.as(a, "devpod-link get github"); strings.Contains(got, github) {
		t.Error("it is given out again after another break")
	}
	h.on()
	r.within(mostWait, "it is asked for anew", func() bool { return strings.Contains(r.as(a, "devpod-link get github"), github) })
	if n := h.asks()["github"]; n != before["github"]+1 {
		t.Errorf("github was asked for %d times after it was taken back, not once", n-before["github"])
	}
}

// story logs what a chat is told until is says so, and gives when it first had a reason.
func (r *podRig) story(id string, most time.Duration, what string, is func(status, why string) bool) (reason time.Duration) {
	r.Helper()
	began, last := time.Now(), ""
	r.within(most, what, func() bool {
		status, place, why := r.chats.Status(id)
		if now := fmt.Sprintf("%s, place %d: %s", status, place, why); now != last {
			last = now
			r.Logf("after %v: %s", time.Since(began).Round(100*time.Millisecond), now)
		}
		if why != "" && reason == 0 {
			reason = time.Since(began)
		}
		return is(status, why)
	})
	return reason
}

func TestDockerFullOrAway(t *testing.T) {
	t.Run("full", func(t *testing.T) {
		r := newHeavyRig(t, 2)
		var ids []string
		for i := range 4 {
			ids = append(ids, r.open(fmt.Sprintf("p%d", i), "run: echo hi"))
			if i == 1 {
				r.answers(ids, 1, mostWait)
			}
		}
		for i, id := range ids[2:] {
			r.story(id, mostWait, "it is told that it waits", func(status, why string) bool {
				_, place, _ := r.chats.Status(id)
				return status == fleetapi.ChatQueued && place == i+1 && strings.Contains(why, "all 2 devpods are taken")
			})
		}
		for i := range 2 { // each that ends lets the next one in
			r.within(mostWait, "one is ended", func() bool { // it says so while something is done to it
				_, err := r.pods.Destroy(r.soon(), fmt.Sprintf("p%d", i))
				return err == nil
			})
			_, took := r.answers(ids[i+2:i+3], 1, mostWait)
			t.Logf("answered %v after a place was free", took[ids[i+2]].Round(100*time.Millisecond))
		}
		if l := r.pods.List(); len(l.Devpods) != 2 {
			t.Errorf("%d devpods run, of at most 2", len(l.Devpods))
		}
	})

	t.Run("no image", func(t *testing.T) {
		r := newHeavyRig(t, 2)
		late := r.pods.Image + "-late"
		r.pods.mu.Lock()
		there := r.pods.Image
		r.pods.Image = late // nothing has been made yet
		r.pods.mu.Unlock()
		t.Cleanup(func() { _, _ = r.pods.docker(r.soon(), nil, "rmi", "-f", late) })
		id := r.open("ann", "run: echo hi")
		r.story(id, mostWait, "it is told that its devpod did not start", func(_, why string) bool { return strings.Contains(why, "did not start") })
		if out, err := r.pods.docker(r.soon(), nil, "tag", there, late); err != nil {
			t.Fatalf("%s %v", out, err)
		}
		_, took := r.answers([]string{id}, 1, mostWait)
		t.Logf("answered %v after the image was there", took[id].Round(100*time.Millisecond))
	})

	// The first refuses at once; from the second nothing ever comes back.
	for what, host := range map[string]string{"refused": "tcp://127.0.0.1:1", "silent": "tcp://192.0.2.1:2375"} {
		t.Run("away from the start "+what, func(t *testing.T) {
			r, away := awayRig(t)
			away(host)
			id := r.open("ann", "run: echo hi")
			r.story(id, mostWait, "it is told why it has no devpod", func(_, why string) bool { return why != "" })
			away("")
			_, took := r.answers([]string{id}, 1, mostWait)
			t.Logf("answered %v after the machine was back", took[id].Round(100*time.Millisecond))
		})
		t.Run("away later "+what, func(t *testing.T) {
			r, away := awayRig(t)
			id := r.open("ann", "run: echo hi")
			r.answers([]string{id}, 1, mostWait)
			r.backup(id, "")
			away(host)
			r.send(id, "run: echo again")
			began, told := time.Now(), false
			for last := ""; time.Since(began) < mostWait; time.Sleep(200 * time.Millisecond) {
				status, _, why := r.chats.Status(id)
				if now := status + ": " + why; now != last {
					last = now
					t.Logf("after %v: %s", time.Since(began).Round(100*time.Millisecond), now)
				}
				told = told || why != ""
			}
			if !told {
				t.Error("the chat was told nothing in 90 seconds without its machine")
			}
			away("")
			got, took := r.answers([]string{id}, 2, mostWait)
			t.Logf("answered %v after the machine was back: %q", took[id].Round(100*time.Millisecond), got[id])
			if !strings.HasPrefix(got[id], "1 before") {
				t.Errorf("it did not go on from its session: %q", got[id])
			}
		})
	}
}

// awayRig is a rig whose docker can be sent to another host while it runs, "" for the real one.
func awayRig(t *testing.T) (r *attackRig, away func(host string)) {
	dir := t.TempDir()
	cli, host := filepath.Join(dir, "docker"), filepath.Join(dir, "host")
	script := "#!/bin/sh\nh=$(cat '" + host + "' 2>/dev/null)\n[ -z \"$h\" ] || exec docker -H \"$h\" \"$@\"\nexec docker \"$@\"\n"
	if err := os.WriteFile(cli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	was := dockerCLI
	dockerCLI = []string{cli}
	t.Cleanup(func() { dockerCLI = was })
	r = newHeavyRig(t, 2)
	away = func(at string) {
		if err := os.WriteFile(host+".part", []byte(at), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(host+".part", host); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { away("") }) // before the rig's own, which removes the devpods
	return r, away
}
