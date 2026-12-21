// Package mirror keeps a host's git mirrors of the canonical repos: canonical
// heads go out to each mirror, the agents' fleet/* branches come back, and
// neither side's work is ever overwritten.
package mirror

import (
	"sort"
	"strings"
)

// Update sets Ref from Old ("" when it is new) to New. Rescue keeps Old
// under a rescue ref first: the update is not a fast-forward.
type Update struct {
	Ref, Old, New string
	Rescue        bool
}

// Skip is a ref a plan leaves alone, and why.
type Skip struct{ Ref, Why string }

// Ancestor reports whether commit a is an ancestor of (or is) commit b.
type Ancestor func(a, b string) bool

const (
	heads    = "refs/heads/"
	agentPfx = "refs/heads/fleet/"
	origin   = "refs/remotes/origin/"
	tags     = "refs/tags/"
)

// fleetd's own refs: snapshots and rescues of agents' work, kept on both sides.
var fleetRefs = []string{"refs/fleet/snap/", "refs/fleet/rescue/"}

func isFleetRef(r string) bool {
	for _, p := range fleetRefs {
		if strings.HasPrefix(r, p) {
			return true
		}
	}
	return false
}

// Outgoing is what canonical sends a mirror: each branch (the fresher of the
// local branch and origin's), tags and fleetd's own refs. Agents' fleet/*
// branches never go out.
func Outgoing(canon map[string]string, anc Ancestor) map[string]string {
	out := map[string]string{}
	names := map[string]bool{}
	for r, sha := range canon {
		switch {
		case strings.HasPrefix(r, origin):
			names[strings.TrimPrefix(r, origin)] = true
		case strings.HasPrefix(r, heads):
			names[strings.TrimPrefix(r, heads)] = true
		case strings.HasPrefix(r, tags), isFleetRef(r):
			out[r] = sha
		}
	}
	for n := range names {
		if n == "HEAD" || strings.HasPrefix(n, "fleet/") {
			continue
		}
		l, lok := canon[heads+n]
		o, ook := canon[origin+n]
		switch {
		case !ook, lok && (l == o || anc(o, l)):
			out[heads+n] = l
		default:
			out[heads+n] = o
		}
	}
	return out
}

// PlanPush is how a mirror catches up with canonical. A branch moves only by
// fast-forward; a tag or one of fleetd's own refs is only created.
func PlanPush(canon, mirror map[string]string, anc Ancestor) ([]Update, []Skip) {
	var ups []Update
	var skips []Skip
	out := Outgoing(canon, anc)
	for _, r := range sorted(out) {
		want := out[r]
		have, ok := mirror[r]
		switch {
		case ok && have == want:
		case !ok:
			ups = append(ups, Update{Ref: r, New: want})
		case isFleetRef(r):
			skips = append(skips, Skip{r, "the mirror's differs: kept, and taken back under its own name"})
		case strings.HasPrefix(r, tags):
			skips = append(skips, Skip{r, "the mirror's tag differs"})
		case anc(have, want):
			ups = append(ups, Update{Ref: r, Old: have, New: want})
		default:
			skips = append(skips, Skip{r, "not a fast-forward: the mirror's branch has commits canonical lacks"})
		}
	}
	return ups, skips
}

// Fetch is what PlanFetch needs besides the refs.
type Fetch struct {
	// CheckedOut are branches checked out in a canonical worktree: never moved.
	CheckedOut map[string]bool
	// Owns reports whether a fleet/<agent>/ branch is one of this host's
	// agents': taken even when it was rebased, its old tip rescued.
	Owns func(ref string) bool
	// Elsewhere are branches another host's mirror has at another commit.
	Elsewhere map[string]bool
	// Host names the copy of a fleetd ref the mirror made differently.
	Host string
}

// PlanFetch is what canonical takes back from a mirror: the agents' fleet/*
// branches and fleetd's refs, never overwriting canonical's. A branch of this
// host's own agents is taken even when it is not a fast-forward (its old tip
// rescued); any other moves only by fast-forward, and a name two hosts both
// pushed is left alone.
func PlanFetch(canon, mirror map[string]string, anc Ancestor, p Fetch) ([]Update, []Skip) {
	var ups []Update
	var skips []Skip
	for _, r := range sorted(mirror) {
		want := mirror[r]
		have, ok := canon[r]
		switch {
		case isFleetRef(r):
			if !ok {
				ups = append(ups, Update{Ref: r, New: want})
			} else if have != want && p.Host != "" {
				if _, taken := canon[r+"-"+p.Host]; !taken {
					ups = append(ups, Update{Ref: r + "-" + p.Host, New: want})
				}
			}
		case !strings.HasPrefix(r, agentPfx):
		case ok && have == want:
		case p.Elsewhere[r]:
			skips = append(skips, Skip{r, "pushed from two hosts: another host's mirror has it at another commit"})
		case p.CheckedOut[r]:
			skips = append(skips, Skip{r, "checked out in a canonical worktree"})
		case !ok:
			ups = append(ups, Update{Ref: r, New: want})
		case anc(have, want):
			ups = append(ups, Update{Ref: r, Old: have, New: want})
		case anc(want, have): // canonical is ahead: nothing to take
		case p.Owns != nil && p.Owns(r):
			ups = append(ups, Update{Ref: r, Old: have, New: want, Rescue: true})
		default:
			skips = append(skips, Skip{r, "diverged, and not a branch of this host's agents: canonical and the mirror both have commits the other lacks"})
		}
	}
	return ups, skips
}

func sorted(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
