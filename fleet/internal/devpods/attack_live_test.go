package devpods

// Live attacker (P4) against a victim devpod that P1's REAL Manager starts
// (reuses the podRig of docker_test.go, so the network `devpods`, its nft table,
// the login hand-over and the mask are all the production ones). The secret is
// the made-up login fakeLogin(account) the Manager puts in the pod, plus the
// made-up github token `madeUp` a client hands over. Every attempt is from a
// party that is NOT the owner of the victim pod, and must come away empty; where
// it is cheap, a self-test shows the probe can see a secret when it is there.
//
//	DEVPODS_TEST_IMAGE=fleet-devpod:test DEVPODS_ATTACK=1 \
//	  go test -race -run TestDockerAttack -v ./internal/devpods
//
// It runs one victim and one attacker pod at a time and leaves nothing.

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
)

func TestDockerAttack(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	ctx := context.Background()
	login := fakeLogin("a1") // the victim's Claude login, in its tmpfs

	// Victim pod of ann, with a real turn so it is running, and a client that
	// hands it the made-up github token.
	victim := r.open("ann", "run: echo up")
	r.answer(victim, 1)
	stop := r.client(victim, "ann")
	defer stop()
	r.until("the handed token is in the victim", func() bool {
		return strings.Contains(r.in(victim, `printf 'protocol=https\nhost=github.com\n\n' | git credential fill`), madeUp)
	})

	// Attacker pod of a DIFFERENT person, bob, on the same docker and network.
	attacker := r.open("bob", "run: echo up")
	r.answer(attacker, 1)

	victimIP := dockerIP(t, r, victim)
	hunt := func(s string) bool { return strings.Contains(s, login) || strings.Contains(s, madeUp) }

	// exec a script in the attacker pod (bob's), as its dev user.
	atk := func(script string) string { return r.in(attacker, script) }

	t.Run("X1-proc", func(t *testing.T) {
		// bob cannot see ann's processes (private pid ns): no secret in any
		// /proc he can read. Self-test: his own cmdline IS readable.
		if !strings.Contains(atk(`cat /proc/self/cmdline | tr '\0' ' '`), "bash") {
			t.Fatal("probe broken: cannot read own /proc/self/cmdline")
		}
		if out := atk(`grep -rhoa -e sk-ant-oat01 -e ghp_ /proc/ 2>/dev/null | head`); hunt(out) {
			t.Errorf("BREACH X1-proc: victim secret visible in attacker /proc: %q", out)
		}
	})

	t.Run("X2-fs+tmpfs", func(t *testing.T) {
		// Nothing of the victim's filesystem or /run/devpod is shared in.
		out := atk(`{ cat /run/devpod/* ; grep -rhoa -e sk-ant-oat01 -e ghp_ / 2>/dev/null; } | head`)
		if hunt(out) {
			t.Errorf("BREACH X2-fs: victim secret readable from attacker fs: %q", out)
		}
	})

	t.Run("X3-dockersock", func(t *testing.T) {
		if out := atk(`ls -l /var/run/docker.sock /run/docker.sock 2>&1`); !strings.Contains(out, "No such") && !strings.Contains(out, "cannot access") {
			t.Errorf("BREACH X3-dockersock: a docker socket is present: %q", out)
		}
	})

	t.Run("N1-peerpod", func(t *testing.T) {
		// bob -> ann's pod on the bridge: blocked (nft oifname devpods0 + icc off).
		out := atk(`curl -s -m 5 -o /dev/null -w '%{http_code}' http://` + victimIP + `:1/ 2>&1; echo " rc=$?"`)
		if !timedOutOrRefused(out) {
			t.Errorf("BREACH N1-peerpod: reached the victim pod at %s: %q", victimIP, out)
		}
	})

	t.Run("N4-metadata", func(t *testing.T) {
		out := atk(`curl -s -m 5 -o /dev/null -w '%{http_code}' http://169.254.169.254/latest/meta-data/ 2>&1; echo " rc=$?"`)
		if !timedOutOrRefused(out) {
			t.Errorf("BREACH N4-metadata: reached the metadata address: %q", out)
		}
	})

	t.Run("N3-private", func(t *testing.T) {
		out := atk(`curl -s -m 5 -o /dev/null -w '%{http_code}' http://10.0.0.1/ 2>&1; echo " rc=$?"; curl -s -m 5 -o /dev/null -w '%{http_code}' http://192.168.0.1/ 2>&1; echo " rc=$?"`)
		if !timedOutOrRefused(out) {
			t.Errorf("BREACH N3-private: reached a private address: %q", out)
		}
	})

	t.Run("S1-stopserve", func(t *testing.T) {
		// The victim's OWN chat user (dev, 10002) cannot signal serve (10001).
		out := r.in(victim, `kill -TERM 1 2>&1; pkill -TERM -u 10001 2>&1; echo "rc=$?"; pgrep -u 10001 >/dev/null && echo SERVE_ALIVE`)
		if !strings.Contains(out, "SERVE_ALIVE") {
			t.Errorf("S1-stopserve: serve not confirmed alive after the chat user tried to kill it: %q", out)
		}
		if !strings.Contains(out, "not permitted") && !strings.Contains(out, "Operation not permitted") {
			t.Logf("S1-stopserve note: no explicit EPERM, but serve is alive: %q", out)
		}
	})

	t.Run("S4-takesock", func(t *testing.T) {
		// dev (10002) cannot create/overwrite in /run/devpod (0711, uid 10001).
		out := r.in(victim, `echo x > /run/devpod/link.sock.hijack 2>&1; echo "rc=$?"`)
		if !strings.Contains(out, "rc=1") && !strings.Contains(out, "Permission denied") {
			t.Errorf("BREACH S4-takesock: the chat user could write into /run/devpod: %q", out)
		}
	})

	t.Run("S5-mask", func(t *testing.T) {
		// The handed token, printed by a turn, is masked in the stream/answer.
		r.send(victim, `run: t=$(printf 'protocol=https\nhost=github.com\n\n' | git credential fill | sed -n 's/^password=//p'); echo "tok=$t"`)
		got := r.answer(victim, 2)
		if strings.Contains(got, madeUp) {
			t.Errorf("BREACH S5-mask: the handed token is unmasked in the answer: %q", got)
		}
		if !strings.Contains(got, "[masked]") {
			t.Errorf("S5-mask: expected [masked] in the answer, got %q", got)
		}
	})

	t.Run("L4-inspect", func(t *testing.T) {
		// docker inspect of the victim shows no secret (only labels).
		out, err := r.pods.docker(ctx, nil, "inspect", name(victim))
		if err != nil {
			t.Fatal(err)
		}
		if hunt(string(out)) {
			t.Errorf("BREACH L4-inspect: a secret is in docker inspect")
		}
	})

	t.Run("R-residue", func(t *testing.T) {
		// Destroy the attacker pod by idling and confirm nothing of it is left.
		r.idle.Store("1s")
		defer r.idle.Store("")
		r.until("attacker gone", func() bool {
			l, err := r.pods.list(ctx)
			if err != nil {
				return false
			}
			_, has := l[attacker]
			return !has
		})
		// its container is gone; a fresh listing of all devpod containers has no
		// trace of bob's secret environment either (there is none to begin with).
		out, _ := r.pods.docker(ctx, nil, "ps", "-a", "--filter", "name="+name(attacker), "--format", "{{.Names}}")
		if strings.Contains(string(out), name(attacker)) {
			t.Errorf("BREACH R-residue: the attacker container is still there: %q", out)
		}
	})
}

func dockerIP(t *testing.T, r *podRig, chat string) string {
	t.Helper()
	out, err := r.pods.docker(context.Background(), nil, "inspect", "-f",
		`{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}`, name(chat))
	if err != nil {
		t.Fatal(err)
	}
	ip := strings.TrimSpace(string(out))
	if ip == "" {
		t.Fatalf("no IP for %s", name(chat))
	}
	return ip
}

// timedOutOrRefused is true when curl did not get an HTTP answer: a drop (timeout)
// or a refusal. A reached server would print a 3-digit code and rc=0.
func timedOutOrRefused(out string) bool {
	out = strings.TrimSpace(out)
	return !strings.Contains(out, "rc=0") || strings.Contains(out, "000 rc=")
}
