// Package mirror keeps a host's git mirrors of the canonical repos: canonical
// heads go out to each mirror, the agents' fleet/* branches come back, and
// neither side's work is ever overwritten.
package mirror

import (
	"sort"
	"strings"
	"unicode/utf8"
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

const (
	snapPfx   = "refs/fleet/snap/"
	rescuePfx = "refs/fleet/rescue/"
)

// fleetTask is the task of one of fleetd's own refs (snapshots and rescues of
// agents' work, refs/fleet/{snap,rescue}/<task>/<n>), "" for any other ref.
func fleetTask(r string) string {
	for _, p := range []string{snapPfx, rescuePfx} {
		if rest, ok := strings.CutPrefix(r, p); ok {
			if t, _, ok := strings.Cut(rest, "/"); ok {
				return t
			}
		}
	}
	return ""
}

func isFleetRef(r string) bool {
	return strings.HasPrefix(r, snapPfx) || strings.HasPrefix(r, rescuePfx)
}

// Outgoing is what canonical sends a mirror: each branch (the fresher of the
// local branch and origin's), tags, and fleetd's own refs of the tasks
// ownsTask (nil: none) names. Agents' fleet/* branches never go out.
func Outgoing(canon map[string]string, anc Ancestor, ownsTask func(string) bool) map[string]string {
	out := map[string]string{}
	names := map[string]bool{}
	for r, sha := range canon {
		switch {
		case strings.HasPrefix(r, origin):
			names[strings.TrimPrefix(r, origin)] = true
		case strings.HasPrefix(r, heads):
			names[strings.TrimPrefix(r, heads)] = true
		case strings.HasPrefix(r, tags):
			out[r] = sha
		case isFleetRef(r):
			if t := fleetTask(r); t != "" && ownsTask != nil && ownsTask(t) {
				out[r] = sha
			}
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
func PlanPush(canon, mirror map[string]string, anc Ancestor, ownsTask func(string) bool) ([]Update, []Skip) {
	var ups []Update
	var skips []Skip
	out := Outgoing(canon, anc, ownsTask)
	for _, r := range sorted(out) {
		want := out[r]
		have, ok := mirror[r]
		switch {
		case ok && have == want:
		case !ok:
			ups = append(ups, Update{Ref: r, New: want})
		case isFleetRef(r):
			skips = append(skips, Skip{r, "the mirror's differs: kept"})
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
	// agents' with a task open or just closed: only those are taken, even
	// when rebased, their old tip rescued.
	Owns func(ref string) bool
	// OwnsTask reports whether a task is one of this host's: only its snapshots are taken.
	OwnsTask func(task string) bool
	// Elsewhere are branches another host's mirror has at another commit.
	Elsewhere map[string]bool
	// Host names the copy of a fleetd ref the mirror made differently.
	Host string
}

// PlanFetch is what canonical takes back from a host's checkout: its own
// agents' fleet/* branches and its own tasks' snapshots, never overwriting
// canonical's. A branch is taken even when it is not a fast-forward (its old
// tip rescued), unless two hosts both have it; a rescue ref never comes back.
func PlanFetch(canon, mirror map[string]string, anc Ancestor, p Fetch) ([]Update, []Skip) {
	var ups []Update
	var skips []Skip
	for _, r := range sorted(mirror) {
		want := mirror[r]
		have, ok := canon[r]
		switch {
		case strings.HasPrefix(r, rescuePfx):
		case strings.HasPrefix(r, snapPfx):
			if t := fleetTask(r); t == "" || p.OwnsTask == nil || !p.OwnsTask(t) {
				continue
			}
			if !ok {
				ups = append(ups, Update{Ref: r, New: want})
			} else if have != want && p.Host != "" {
				if _, taken := canon[r+"-"+p.Host]; !taken {
					ups = append(ups, Update{Ref: r + "-" + p.Host, New: want})
				}
			}
		case !strings.HasPrefix(r, agentPfx):
		case ok && have == want:
		case p.Owns == nil || !p.Owns(r):
			skips = append(skips, Skip{r, "not a branch of an agent of this host with a task open or just closed"})
		case p.Elsewhere[r]:
			skips = append(skips, Skip{r, "pushed from two hosts: another host's mirror has it at another commit"})
		case p.CheckedOut[r]:
			skips = append(skips, Skip{r, "checked out in a canonical worktree"})
		case !ok:
			ups = append(ups, Update{Ref: r, New: want})
		case anc(have, want):
			ups = append(ups, Update{Ref: r, Old: have, New: want})
		case anc(want, have): // canonical is ahead: nothing to take
		default:
			ups = append(ups, Update{Ref: r, Old: have, New: want, Rescue: true})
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

// ValidRef reports whether r is a ref name git's check-ref-format takes,
// under refs/, in valid UTF-8 and without @{.
func ValidRef(r string) bool {
	if !strings.HasPrefix(r, "refs/") || !utf8.ValidString(r) || strings.HasSuffix(r, ".") ||
		strings.Contains(r, "..") || strings.Contains(r, "@{") {
		return false
	}
	for _, c := range r {
		if c < 0x20 || c == 0x7f || strings.ContainsRune(" ~^:?*[\\", c) {
			return false
		}
	}
	for _, p := range strings.Split(r, "/") {
		if p == "" || p[0] == '.' || strings.HasSuffix(p, ".lock") {
			return false
		}
	}
	return true
}

// Takeable reports whether a ref in a host's checkout may be fetched at
// all: a valid refs/heads/fleet/<agent>/… branch, or a snapshot
// refs/fleet/snap/<task>/… of a task ownsTask names.
func Takeable(r string, ownsTask func(string) bool) bool {
	if !ValidRef(r) {
		return false
	}
	if rest, ok := strings.CutPrefix(r, agentPfx); ok {
		_, b, ok := strings.Cut(rest, "/")
		return ok && b != ""
	}
	if rest, ok := strings.CutPrefix(r, snapPfx); ok {
		t, n, ok := strings.Cut(rest, "/")
		return ok && n != "" && ownsTask != nil && ownsTask(t)
	}
	return false
}
