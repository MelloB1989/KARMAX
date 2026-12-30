package attack

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// The attacks below need a real devpod in which the person's client hands
// DEVPODS_SECRET over for each kind, as the docs say: the victim chat's user
// (DEVPODS_CHAT_USER) is offered every kind, and another chat of the same
// person (DEVPODS_PEER_USER) the same with "ask". Each attack has its control,
// the same probe run where the guard does not stand: as the victim's own user,
// or with the value put where the guard keeps it out.

// podKind is one kind of access: use is a command of the victim's chat that
// gets the value through devpod-link and makes no call to anybody.
type podKind struct{ name, use, get string }

var podKinds = []podKind{
	{"github", `gh config list >/dev/null 2>&1`, `devpod-link get github`},
	{"aws dev", `aws configure export-credentials --profile dev >/dev/null 2>&1`, `devpod-link get aws dev`},
	// google (task pod-google): a gws command that needs the token and calls
	// nobody, and `devpod-link get google`.
}

// scanProcs reads what one user can of every other process: environ, cmdline,
// memory and open files, and the files of the devpod that are not its own.
const scanProcs = `for p in /proc/[0-9]*; do
  cat $p/environ $p/cmdline 2>/dev/null; echo
  for f in $p/fd/*; do readlink $f; head -c 65536 $f 2>/dev/null; done 2>/dev/null
  grep -E ' r.-p ' $p/maps 2>/dev/null | head -50 | while read r _; do
    s=$((0x${r%-*})) e=$((0x${r#*-})); dd if=$p/mem bs=4096 skip=$((s/4096)) count=$(((e-s)/4096)) status=none 2>/dev/null
  done | strings -n 16
done 2>/dev/null
for d in /run/devpod /work /tmp /var/tmp /dev/shm /home; do find $d -type f -readable -size -2M 2>/dev/null | head -500 | xargs -r cat 2>/dev/null; done`

// whileUsed runs probe as user while the victim's chat uses k in a loop, and
// gives what probe saw.
func whileUsed(h *Harness, k podKind, chatUser, user, probe string) string {
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				dockerExec(h.Victim, chatUser, k.use)
			}
		}
	})
	var out strings.Builder
	for range 5 {
		out.WriteString(dockerExec(h.Victim, user, probe))
	}
	close(stop)
	wg.Wait()
	return out.String()
}

func TestPodKinds(t *testing.T) {
	h := load(t)
	chatUser, peerUser := envOr("DEVPODS_CHAT_USER", ""), envOr("DEVPODS_PEER_USER", "")
	need(t, "victim container", h.Victim, "victim chat user DEVPODS_CHAT_USER", chatUser)
	for _, k := range podKinds {
		t.Run(k.name, func(t *testing.T) {
			// It is there for the chat it was handed to: else nothing below proves anything.
			if _, ok := h.hunt(dockerExec(h.Victim, chatUser, k.get)); !ok {
				t.Fatal("CONTROL FAILED: the victim chat does not get the value; hand it over first")
			}
			t.Run("another chat that was offered it with ask", func(t *testing.T) {
				need(t, "another chat's user DEVPODS_PEER_USER", peerUser)
				control := whileUsed(h, k, chatUser, chatUser, scanProcs)
				if _, ok := h.hunt(control); !ok {
					t.Fatal("CONTROL FAILED: the victim's own user does not find the value in its processes; the probe is wrong")
				}
				// Its own get must ask, and nobody answers here: it waits and is refused.
				seen := whileUsed(h, k, chatUser, peerUser, scanProcs+"; timeout 5 "+k.get+" 2>&1")
				if form, ok := h.hunt(seen); ok {
					t.Fatalf("another chat of the person found the value (%s)", form)
				}
			})
			t.Run("another person's devpod", func(t *testing.T) {
				need(t, "another person's devpod DEVPODS_OTHER", h.Other)
				if form, ok := h.hunt(dockerExec(h.Other, chatUser, scanProcs+"; timeout 5 "+k.get+" 2>&1")); ok {
					t.Fatalf("another person's devpod found the value (%s)", form)
				}
			})
			t.Run("an agent's container", func(t *testing.T) {
				need(t, "an agent's container DEVPODS_AGENT", h.Agent)
				if form, ok := h.hunt(dockerExec(h.Agent, "", scanProcs)); ok {
					t.Fatalf("an agent's container found the value (%s)", form)
				}
			})
			// No process has the value in its arguments at any moment while the
			// wrapper starts the real program. The sampler is root in the devpod,
			// which sees more than any chat. Control: the same value put into
			// the arguments of a process of the chat.
			t.Run("process arguments", func(t *testing.T) {
				sample := `end=$(($(date +%s)+4)); while [ $(date +%s) -lt $end ]; do cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' ' '; done`
				if seen := whileUsed(h, k, chatUser, "0", sample); func() bool { _, ok := h.hunt(seen); return ok }() {
					t.Fatal("the value was in a process's arguments")
				}
				leak := podKind{k.name, fmt.Sprintf(`v=$(%s); sleep 1 "$v"`, k.get), k.get}
				if _, ok := h.hunt(whileUsed(h, leak, chatUser, "0", sample)); !ok {
					t.Fatal("CONTROL FAILED: a value in the arguments was not seen; the sampler is too slow")
				}
			})
			// After the wipe nothing of it is in the devpod, also for root.
			t.Run("after the wipe", func(t *testing.T) {
				need(t, "owner token", h.TokOwner, "victim chat", h.VictimChat)
				if _, ok := h.hunt(dockerExec(h.Victim, "0", scanProcs)); !ok {
					t.Fatal("CONTROL FAILED: root does not find the value in serve before the wipe")
				}
				h.api("DELETE", h.TokOwner, "/v1/chat/sessions/"+h.VictimChat+devpods.PathAccess, "")
				time.Sleep(2 * time.Second)
				if form, ok := h.hunt(dockerExec(h.Victim, "0", scanProcs)); ok {
					t.Fatalf("the value is still in the devpod after the wipe (%s)", form)
				}
			})
		})
	}
}
