// Package mirror keeps a host's git mirrors of the canonical repos: canonical
// heads go out to each mirror, the agents' fleet/* branches come back, and
// neither side's work is ever overwritten.
package mirror

import (
	"path"
	"slices"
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
	remotes  = "refs/remotes/"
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

// Scope is which of canonical's branches go to a mirror.
type Scope struct {
	// Patterns are sync.branches: path.Match patterns on a branch name, or "<prefix>/**". Empty is every branch that
	// is on a remote.
	Patterns []string
	// Named always go, whatever their prefix or the patterns: the repo's base and the branches open tasks start from.
	Named []string
}

// takes reports whether a branch that is not named goes: never a fleet/* one; else by the patterns, or, with none,
// when some remote has it.
func (sc Scope) takes(n string, onRemote bool) bool {
	switch {
	case strings.HasPrefix(n, "fleet/"):
		return false
	case len(sc.Patterns) == 0:
		return onRemote
	}
	return slices.ContainsFunc(sc.Patterns, func(p string) bool { return Matches(p, n) })
}

// Matches reports whether a pattern of sync.branches takes branch n.
func Matches(pattern, n string) bool {
	if pre, ok := strings.CutSuffix(pattern, "/**"); ok {
		return strings.HasPrefix(n, pre+"/")
	}
	ok, _ := path.Match(pattern, n)
	return ok
}

func (sc Scope) named() map[string]bool {
	named := map[string]bool{}
	for _, n := range sc.Named {
		named[n] = n != ""
	}
	return named
}

// Aside is the name a named local branch that diverged from origin's goes under beside origin's.
func Aside(n string) string { return "base/" + n }

// Outgoing is what canonical sends a mirror: tags, fleetd's own refs of the tasks ownsTask (nil: none) names, and the
// branches sc lets go. A branch goes as the fresher of the local branch and origin's, origin's when they diverged; a
// named one that diverged goes as origin's and, under Aside, as the local one too, unless a branch of that name goes.
// A local branch on no remote goes only when named or matched; a fleet/* branch only when named.
func Outgoing(canon map[string]string, anc Ancestor, ownsTask func(string) bool, sc Scope) map[string]string {
	out := map[string]string{}
	names := map[string]bool{}
	remote := map[string]bool{} // branches some remote has
	for r, sha := range canon {
		switch {
		case strings.HasPrefix(r, origin):
			names[strings.TrimPrefix(r, origin)] = true
			remote[strings.TrimPrefix(r, origin)] = true
		case strings.HasPrefix(r, remotes):
			if _, n, ok := strings.Cut(strings.TrimPrefix(r, remotes), "/"); ok {
				remote[n] = true
			}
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
	named := sc.named()
	var aside []string
	for n := range names {
		if n == "HEAD" || !named[n] && !sc.takes(n, remote[n]) {
			continue
		}
		l, lok := canon[heads+n]
		o, ook := canon[origin+n]
		switch {
		case !ook, lok && (l == o || anc(o, l)):
			out[heads+n] = l
		default:
			out[heads+n] = o
			if named[n] && lok && !anc(l, o) {
				aside = append(aside, n)
			}
		}
	}
	for _, n := range aside {
		if a := Aside(n); !names[a] {
			out[heads+a] = canon[heads+n]
		}
	}
	return out
}

// Held are canonical's local branches that stay home only because no remote has them: not named, not matched by a
// pattern, and no agent's fleet/* branch. Sorted.
func Held(canon map[string]string, sc Scope) []string {
	remote := map[string]bool{}
	for r := range canon {
		if rest, ok := strings.CutPrefix(r, remotes); ok {
			if _, n, ok := strings.Cut(rest, "/"); ok {
				remote[n] = true
			}
		}
	}
	named := sc.named()
	var out []string
	for r := range canon {
		n, ok := strings.CutPrefix(r, heads)
		if !ok || remote[n] || named[n] || strings.HasPrefix(n, "fleet/") || sc.takes(n, false) {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Diverged are the named branches whose local branch and origin's each have commits the other lacks, sorted.
func Diverged(canon map[string]string, anc Ancestor, names []string) []string {
	var out []string
	for _, n := range names {
		l, lok := canon[heads+n]
		o, ook := canon[origin+n]
		if n != "" && lok && ook && l != o && !anc(o, l) && !anc(l, o) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// PlanPush is how a mirror catches up with canonical. A branch moves only by
// fast-forward; a tag or one of fleetd's own refs is only created.
func PlanPush(canon, mirror map[string]string, anc Ancestor, ownsTask func(string) bool, sc Scope) ([]Update, []Skip) {
	var ups []Update
	var skips []Skip
	out := Outgoing(canon, anc, ownsTask, sc)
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
