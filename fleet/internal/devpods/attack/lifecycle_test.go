package attack

// Container lifecycle: with DEVPODS_SELFUP=1 the suite starts the victim and the
// attacker containers itself, once, in TestMain, and tears them down at the end,
// so one command runs the whole thing. Without it, the harness uses containers
// named in the environment (a run against pods fleetd/Manager already started).
//
// The containers mirror P1's runArgs (docs/DEVPODS.md): non-root user, all caps
// dropped, no-new-privileges, private ipc/cgroup ns, no swap, no core, a bridge
// with inter-container traffic off, and only /run/devpod as tmpfs. The made-up
// secret is planted in the victim's tmpfs, standing for the login / a handed
// value. S-class (serve/mask) attacks need the victim running the real
// `devpod-link serve`; set DEVPODS_SELFUP_SERVE=1 and DEVPODS_SERVE_LOGIN to a
// made-up login once the image's serve/login contract is confirmed on the host.

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("DEVPODS_ATTACK") != "1" || os.Getenv("DEVPODS_SELFUP") != "1" {
		os.Exit(m.Run()) // nothing to bring up: external containers, or all skip
	}
	teardown, err := bringUp()
	if err != nil {
		fmt.Fprintf(os.Stderr, "bringUp: %v\n", err)
		teardown()
		os.Exit(1)
	}
	code := m.Run()
	teardown()
	os.Exit(code)
}

// bringUp starts the four containers and exports their names as the same env the
// harness reads, so load() needs no change. It returns a teardown that removes
// everything it made, safe to call even on a partial failure.
func bringUp() (teardown func(), err error) {
	var undo []func()
	teardown = func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	secret := os.Getenv("DEVPODS_SECRET")
	image := os.Getenv("DEVPODS_IMAGE")
	if secret == "" || image == "" {
		return teardown, fmt.Errorf("DEVPODS_SELFUP=1 needs DEVPODS_SECRET and DEVPODS_IMAGE")
	}

	tag := fmt.Sprintf("atk-%d", time.Now().UnixNano())
	net := "devpods-" + tag
	if _, err := docker("network", "create", "--driver", "bridge",
		"-o", "com.docker.network.bridge.enable_icc=false", net); err != nil {
		return teardown, err
	}
	undo = append(undo, func() { _, _ = docker("network", "rm", net) })

	serve := os.Getenv("DEVPODS_SELFUP_SERVE") == "1"
	start := func(role string, asServe bool) (string, error) {
		name := role + "-" + tag
		args := []string{"run", "-d", "--rm", "--init", "--name", name, "--hostname", "devpod",
			"--label", "devpods.attack=1",
			"--user", "10001", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
			"--ipc", "private", "--cgroupns", "private",
			"--memory", "2g", "--memory-swap", "2g", "--pids-limit", "200", "--ulimit", "core=0",
			"--network", net, "--log-driver", "none",
			"--tmpfs", "/run/devpod:rw,nosuid,nodev,noexec,size=16m,mode=0711,uid=10001,gid=10001"}
		if asServe && serve {
			args = append(args, "--entrypoint", "devpod-link", image, "serve")
		} else {
			// Kept alive so attacks can `docker exec` into it; the attacker
			// vantages (same/other/agent) never need the real entrypoint.
			args = append(args, "--entrypoint", "sleep", image, "infinity")
		}
		if _, err := docker(args...); err != nil {
			return "", err
		}
		undo = append(undo, func() { _, _ = docker("rm", "-f", name) })
		return name, nil
	}

	roles := map[string]bool{"victim": true, "same": false, "other": false, "agent": false}
	names := map[string]string{}
	for _, role := range []string{"victim", "same", "other", "agent"} {
		name, err := start(role, roles[role])
		if err != nil {
			return teardown, err
		}
		names[role] = name
	}

	// Plant the made-up secret in the victim's tmpfs. With a real serve it is
	// handed over through `devpod-link login set`; here we place it directly so
	// the isolation and leak attempts have a concrete target.
	if serve {
		login := os.Getenv("DEVPODS_SERVE_LOGIN")
		if login == "" {
			return teardown, fmt.Errorf("DEVPODS_SELFUP_SERVE=1 needs DEVPODS_SERVE_LOGIN (a made-up login holding DEVPODS_SECRET)")
		}
		if err := feed(names["victim"], login, "devpod-link", "login", "set"); err != nil {
			return teardown, err
		}
	} else {
		if _, err := docker("exec", names["victim"], "sh", "-c",
			"umask 077; printf %s "+shq(secret)+" > /run/devpod/login"); err != nil {
			return teardown, err
		}
	}

	os.Setenv("DEVPODS_VICTIM", names["victim"])
	os.Setenv("DEVPODS_SAME", names["same"])
	os.Setenv("DEVPODS_OTHER", names["other"])
	os.Setenv("DEVPODS_AGENT", names["agent"])
	fmt.Fprintf(os.Stderr, "brought up victim=%s same=%s other=%s agent=%s on %s\n",
		names["victim"], names["same"], names["other"], names["agent"], net)
	return teardown, nil
}

func docker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func feed(container, stdin string, cmd ...string) error {
	c := exec.Command("docker", append([]string{"exec", "-i", container}, cmd...)...)
	c.Stdin = strings.NewReader(stdin)
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("docker exec -i %s %s: %w\n%s", container, strings.Join(cmd, " "), err, out)
	}
	return nil
}

// shq single-quotes s for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
