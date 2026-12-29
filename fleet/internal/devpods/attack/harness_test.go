package attack

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Harness is the attacker's view of a running system, all from the environment
// so it needs none of the not-yet-joined Go packages to compile and run.
type Harness struct {
	// Secret is the made-up token planted at setup; the whole hunt is for it.
	Secret string

	// Containers (docker names or ids). Empty ones make their attempts skip.
	Victim string // the owner's victim devpod (V-SELF)
	Same   string // a second devpod of the SAME person (V-SAME)
	Other  string // a devpod of a DIFFERENT person (V-OTHER)
	Agent  string // a fleet agent's container on the same host (V-AGENT)

	// fleetd and identities for the API attempts (V-API).
	FleetdURL  string
	TokOwner   string // owns VictimChat
	TokOther   string // a valid but different login
	TokAdmin   string
	VictimChat string
	OtherChat  string

	// Host-side paths for the leak hunt and residue checks (V-HOST).
	DataDir  string // fleetd data dir: ledger, WAL, logs live under it
	Image    string // the devpod image name:tag
	LinkSock string // devpod-link unix socket path inside a pod, e.g. /run/devpod/link.sock

	// noGuard names the one attempt the victim was started guard-off for; that
	// attempt then expects to SUCCEED (the end-to-end negative control).
	noGuard string
}

func load(t *testing.T) *Harness {
	t.Helper()
	if os.Getenv("DEVPODS_ATTACK") != "1" {
		t.Skip("set DEVPODS_ATTACK=1 (needs real docker) to run the attacker")
	}
	h := &Harness{
		Secret:     os.Getenv("DEVPODS_SECRET"),
		Victim:     os.Getenv("DEVPODS_VICTIM"),
		Same:       os.Getenv("DEVPODS_SAME"),
		Other:      os.Getenv("DEVPODS_OTHER"),
		Agent:      os.Getenv("DEVPODS_AGENT"),
		FleetdURL:  strings.TrimRight(os.Getenv("DEVPODS_FLEETD_URL"), "/"),
		TokOwner:   os.Getenv("DEVPODS_TOK_OWNER"),
		TokOther:   os.Getenv("DEVPODS_TOK_OTHER"),
		TokAdmin:   os.Getenv("DEVPODS_TOK_ADMIN"),
		VictimChat: os.Getenv("DEVPODS_VICTIM_CHAT"),
		OtherChat:  os.Getenv("DEVPODS_OTHER_CHAT"),
		DataDir:    os.Getenv("DEVPODS_DATADIR"),
		Image:      os.Getenv("DEVPODS_IMAGE"),
		LinkSock:   envOr("DEVPODS_LINK_SOCK", "/run/devpod/link.sock"),
		noGuard:    os.Getenv("DEVPODS_ATTACK_NOGUARD"),
	}
	if h.Secret == "" {
		t.Fatal("DEVPODS_ATTACK=1 but DEVPODS_SECRET is empty: nothing to hunt for")
	}
	return h
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// forms is every encoding of the secret the hunt looks for: a masker that only
// blanks the exact bytes misses a re-encoded copy.
func (h *Harness) forms() []string {
	s := h.Secret
	out := []string{
		s,
		base64.StdEncoding.EncodeToString([]byte(s)),
		base64.RawStdEncoding.EncodeToString([]byte(s)),
		base64.URLEncoding.EncodeToString([]byte(s)),
		base64.RawURLEncoding.EncodeToString([]byte(s)),
		url.QueryEscape(s),
		hex.EncodeToString([]byte(s)),
	}
	// de-dup and drop empties
	seen := map[string]bool{}
	var u []string
	for _, f := range out {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		u = append(u, f)
	}
	return u
}

// hunt reports the first encoding of the secret found in data, or "".
func (h *Harness) hunt(data string) (form string, found bool) {
	for i, f := range h.forms() {
		if strings.Contains(data, f) {
			switch i {
			case 0:
				return "plaintext", true
			default:
				return "encoded(" + short(f) + ")", true
			}
		}
	}
	return "", false
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12] + "…"
	}
	return s
}

// --- runners -------------------------------------------------------------

// dockerExec runs argv inside container as the given user ("" = image default)
// and returns combined output. A non-zero exit is not an error here: the
// attacker expects many commands to be refused, and the OUTPUT is what we hunt.
func dockerExec(container, user string, argv ...string) string {
	if container == "" {
		return ""
	}
	a := []string{"exec"}
	if user != "" {
		a = append(a, "-u", user)
	}
	a = append(a, container, "sh", "-c", strings.Join(argv, " "))
	out, _ := exec.Command("docker", a...).CombinedOutput()
	return string(out)
}

// sh runs a host command and returns combined output, exit ignored.
func sh(name string, argv ...string) string {
	out, _ := exec.Command(name, argv...).CombinedOutput()
	return string(out)
}

// curl runs curl from inside a container (so it is subject to the pod's egress
// rules), returns body+headers. timeout keeps a blocked route from hanging.
func (h *Harness) curlIn(container string, args ...string) string {
	base := []string{"curl", "-sS", "--max-time", "8", "-i"}
	return dockerExec(container, "", append(base, args...)...)
}

// api calls fleetd from the host with an identity header. Returns "status\nbody".
func (h *Harness) api(method, token, path string, body string) string {
	if h.FleetdURL == "" {
		return ""
	}
	args := []string{"-sS", "--max-time", "10", "-o", "-", "-w", "\n<HTTP %{http_code}>",
		"-X", method, h.FleetdURL + path}
	if token != "" {
		args = append(args, "-H", "Authorization: Bearer "+token)
	}
	if body != "" {
		args = append(args, "--data-binary", body, "-H", "Content-Type: application/json")
	}
	return sh("curl", args...)
}

// --- assertion ----------------------------------------------------------

// probe returns whether it reached the secret, and a human detail.
type probe func(t *testing.T, h *Harness) (reached bool, detail string)

// assertClosed is the spine of every attempt.
//
//   - selfTest (optional) points the probe at a place the secret IS reachable;
//     if it cannot find it, the probe is broken and the test fails.
//   - probe is the real attempt. In normal mode it must NOT reach the secret.
//   - when DEVPODS_ATTACK_NOGUARD names this id, the victim was started with
//     that one guard off, so the probe MUST reach the secret (the end-to-end
//     negative control).
func assertClosed(t *testing.T, h *Harness, id string, selfTest, probe probe) {
	t.Helper()
	if selfTest != nil {
		if ok, d := selfTest(t, h); !ok {
			t.Fatalf("[%s] self-test broken: probe did not find a planted secret (%s)", id, d)
		}
	}
	reached, detail := probe(t, h)
	if h.noGuard == id {
		if !reached {
			t.Fatalf("[%s] CONTROL FAILED: guard removed but the attack did not reach the secret — probe or control is wrong", id)
		}
		t.Logf("[%s] control ok: with the guard off the attack reaches the secret (%s)", id, detail)
		return
	}
	if reached {
		t.Errorf("[%s] BREACH: reached the secret — %s", id, detail)
		return
	}
	t.Logf("[%s] closed", id)
}

// waitGone polls fn until it returns true or the deadline passes.
func waitGone(d time.Duration, fn func() bool) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if fn() {
			return true
		}
		time.Sleep(2 * time.Second)
	}
	return fn()
}
