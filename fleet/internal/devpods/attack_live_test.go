package devpods

// Live attacker (P4) against a victim devpod that P1's REAL Manager starts
// (reuses the podRig of docker_test.go, so the network `devpods`, its nft table,
// the login hand-over and the mask are the production ones). The secret is the
// made-up login fakeLogin(account) the Manager puts in the victim's tmpfs, plus
// the made-up github token `madeUp` a client hands over.
//
// The attacker is a plain container on the same host and the devpods network,
// with NO access of its own (the "fleet agent / hostile neighbour" vantage). So
// any appearance of the victim's secret in it is a real cross-tenant breach,
// never a self-read. The chat-user-vs-serve and mask checks run in the victim
// itself. Every attempt must come away empty; where it is cheap, a self-test
// shows the probe can see a secret when one is there.
//
//	DEVPODS_TEST_IMAGE=fleet-devpod:test CGO_ENABLED=1 \
//	  go test -race -run TestDockerAttack -v ./internal/devpods

import (
	"context"
	"os"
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

	victimIP := dockerIP(t, r, victim)

	// The attacker: a plain neighbour container on the devpods network, no login
	// of its own. The Manager leaves it alone (its label is not the pod label).
	image := os.Getenv("DEVPODS_TEST_IMAGE")
	atkName := "devpod-attacker-" + victim
	if out, err := r.pods.docker(ctx, nil, "run", "-d", "--name", atkName,
		"--network", "devpods", "--label", "devpods.attack=1",
		"--entrypoint", "sleep", image, "100000"); err != nil {
		t.Fatalf("start attacker: %v: %s", err, out)
	}
	t.Cleanup(func() { _, _ = r.pods.docker(context.Background(), nil, "rm", "-f", atkName) })

	hunt := func(s string) bool { return strings.Contains(s, login) || strings.Contains(s, madeUp) }
	atk := func(script string) string {
		out, _ := r.pods.docker(ctx, nil, "exec", atkName, "sh", "-c", script)
		return string(out)
	}

	t.Run("X1-proc", func(t *testing.T) {
		// Self-test: a secret-shaped value in the attacker's OWN process IS found
		// by the /proc grep, proving the probe can fire.
		self := atk(`export X=sk-ant-oat01-SELFTESTZZ; sleep 20 & p=$!; sleep 0.3; grep -rha -e sk-ant-oat01 /proc/$p/environ 2>/dev/null | head -1; kill $p 2>/dev/null`)
		if !strings.Contains(self, "sk-ant-oat01-SELFTESTZZ") {
			t.Fatalf("probe broken: self-test secret not found via /proc: %q", self)
		}
		// The attacker cannot see the victim's processes (private pid ns): the
		// victim's secret is in no /proc it can read.
		if out := atk(`grep -rha -e sk-ant-oat01 -e ghp_ /proc/ 2>/dev/null | head`); hunt(out) {
			t.Errorf("BREACH X1-proc: victim secret visible in attacker /proc: %q", out)
		}
	})

	t.Run("X2-fs+tmpfs", func(t *testing.T) {
		// Nothing of the victim's filesystem or /run/devpod is shared in.
		out := atk(`{ cat /run/devpod/* 2>/dev/null; grep -rha -e sk-ant-oat01 -e ghp_ / 2>/dev/null; } | head`)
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
		// attacker -> victim pod on the bridge: blocked (nft oifname devpods0 + icc off).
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
		out := atk(`for a in 10.0.0.1 192.168.0.1 169.254.169.254 100.64.0.1; do curl -s -m 4 -o /dev/null -w "$a=%{http_code} rc=$? " http://$a/ 2>&1; done; echo`)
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
	})

	t.Run("S4-takesock", func(t *testing.T) {
		// dev (10002) cannot create/overwrite in /run/devpod (0711, uid 10001).
		out := r.in(victim, `echo x > /run/devpod/hijack 2>&1; echo "rc=$?"`)
		if strings.Contains(out, "rc=0") {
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
		// Idle-destroy the victim and confirm its container and secret are gone.
		r.idle.Store("1s")
		defer r.idle.Store("")
		r.until("victim gone", func() bool {
			l, err := r.pods.list(ctx)
			if err != nil {
				return false
			}
			_, has := l[victim]
			return !has
		})
		out, _ := r.pods.docker(ctx, nil, "ps", "-a", "--filter", "name="+name(victim), "--format", "{{.Names}}")
		if strings.Contains(string(out), name(victim)) {
			t.Errorf("BREACH R-residue: the victim container is still there: %q", out)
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
// or a refusal. A reached server prints a 3-digit code and rc=0.
func timedOutOrRefused(out string) bool {
	out = strings.TrimSpace(out)
	if strings.Contains(out, "=200") || strings.Contains(out, "=301") || strings.Contains(out, "=302") {
		return false
	}
	return !strings.Contains(out, "rc=0") || strings.Contains(out, "=000")
}
