package commstest

import "github.com/MelloB1989/karmax/internal/comms"

// NotChecked is the reason for a capability the suite has no check for yet.
const NotChecked = "the suite has no check for this yet"

// Gaps returns caps with every capability it does not mention declared a gap
// with reason, so a channel lists what it supports and the gaps that have a
// reason of their own.
func Gaps(caps map[comms.Capability]comms.Support, reason string) map[comms.Capability]comms.Support {
	out := make(map[comms.Capability]comms.Support, len(comms.AllCapabilities()))
	for _, c := range comms.AllCapabilities() {
		if s, ok := caps[c]; ok {
			out[c] = s
		} else {
			out[c] = comms.Unsupported(reason)
		}
	}
	return out
}
