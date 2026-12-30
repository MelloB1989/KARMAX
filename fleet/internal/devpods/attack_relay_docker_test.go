package devpods

import (
	"strings"
	"testing"
	"time"
)

// After the wipe, for a value that is much longer than fleetd's next line. The
// relay (devpod-link attach) reads both into the start of one buffer, so what
// the next line covers is gone whatever the relay does, and a short value can
// be covered whole. This hunts for the end of a long one, which nothing covers.
// The same probe before the wipe is the control.
func TestDockerAttackRelayAfterTheWipe(t *testing.T) {
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		end := madeUpValue()
		r.value += strings.Repeat("0123456789", 200) + end
		a1, a2, _ := r.people()
		defer r.client(a2, "ann", k, false)()
		defer r.client(a1, "ann", k, true)()
		r.handOver(a1, k)
		// What a1 itself kept is its own.
		r.as(a1, `pkill -u "$(id -u)" sleep; rm -f work/held`)
		before := r.root("ann", probe, true)
		r.pods.Broker.Wipe(a1)
		time.Sleep(2 * time.Second)
		closed(t, "the end of a long value after the wipe", r.root("ann", probe, true), before, end)
	})
}
