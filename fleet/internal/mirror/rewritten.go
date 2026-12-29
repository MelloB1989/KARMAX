package mirror

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// maxLeft is how many branches that were left on their old commit a brief names.
const maxLeft = 5

// rewritten finds the branches that somebody force-pushed at the repo's source: canonical's origin/<branch> is the
// source's commit, and the mirror's branch is not on the way to it. One whose commits were all on the source before
// moves there (ups, each to be pushed with a lease on its old commit); any other stays, and left says so. Canonical's
// own branch no longer counts where the source has since gone back behind it: it is taken out of canon.
func (s *Syncer) rewritten(ctx context.Context, dir, repo, base string, canon, mirror map[string]string, anc Ancestor) (ups []Update, left []string) {
	if s.FromSource == nil {
		return nil, nil
	}
	sc := s.scope(repo, base)
	named := sc.named()
	var said map[string]bool
	more := 0
	for _, r := range sorted(canon) {
		n, ok := strings.CutPrefix(r, origin)
		if !ok || n == "HEAD" || !named[n] && !sc.takes(n, true) {
			continue
		}
		want, own, have := canon[r], canon[heads+n], mirror[heads+n]
		ahead := own != "" && own != want
		if !ahead && (have == "" || have == want) {
			continue
		}
		if said == nil {
			said = s.FromSource(ctx, repo)
		}
		if !said[n+" "+want] {
			continue
		}
		// Not the base: a merge that fleetd just pushed is ahead of a fetch that began before it.
		if ahead && n != base && anc(want, own) {
			if lost, err := s.unpublished(ctx, dir, n, own, want); err == nil && lost == 0 {
				delete(canon, heads+n)
			}
		}
		if have == "" || have == want || anc(have, want) {
			continue
		}
		behind := anc(want, have)
		if behind && (n == base || canon[heads+n] == have) {
			continue // canonical is ahead of the source, not rewritten
		}
		lost, err := s.unpublished(ctx, dir, n, have, want)
		switch {
		case err == nil && lost == 0:
			ups = append(ups, Update{Ref: heads + n, Old: have, New: want})
		case behind: // the mirror has it all, and more
		case len(left) == maxLeft:
			more++
		case err != nil:
			left = append(left, fmt.Sprintf("Branch %s was rewritten on the remote: %s; here is still %s, as fleetd could not tell whether its commits were on the remote.", n, want, have))
		default:
			left = append(left, fmt.Sprintf("Branch %s was rewritten on the remote: %s; here is still %s, with %d commits that were never on the remote.", n, want, have, lost))
		}
	}
	if more > 0 {
		left = append(left, fmt.Sprintf("The same holds for %d more branches.", more))
	}
	return ups, left
}

// unpublished counts the commits of tip that branch n's source never had: neither want, its commit now, nor any that
// canonical's origin/<n> was at before.
func (s *Syncer) unpublished(ctx context.Context, dir, n, tip, want string) (int, error) {
	was, err := s.git(ctx, dir, "reflog", "show", "--format=%H", origin+n, "--")
	if err != nil {
		return 0, err
	}
	in := tip + "\n^" + want + "\n"
	for _, c := range strings.Fields(was) {
		in += "^" + c + "\n"
	}
	out, err := s.gitIn(ctx, dir, in, "rev-list", "--count", "--stdin")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}
