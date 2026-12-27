package server

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

const (
	keepRead   = 5 * time.Minute  // an extension's yes or no
	keepFailed = 20 * time.Second // that it had no answer
	maxAsked   = 1000             // answers kept
)

// RepoRights says who may read which repo in a chat with an agent: by the
// repos of the group's entry, and by the extension that repo_rights names.
type RepoRights struct {
	Groups *Groups
	// Ask is exthost.Hosts.MayRead.
	Ask func(ctx context.Context, extension string, who ext.Person, repos []string) (map[string]bool, error)
	Log func(format string, a ...any)

	clock func() time.Time // time.Now but in tests
	mu    sync.Mutex
	asked map[string]*asked
}

// asked is one question, for all who have it at once.
type asked struct {
	mu    sync.Mutex
	until time.Time
	may   map[string]bool
	known bool
}

// Reads is agentchat.Manager's. An entry's repos are read from the file each
// time; what the extension said is kept for a while.
func (r *RepoRights) Reads(ctx context.Context, c agentchat.Chat, repos []string) (map[string]bool, bool) {
	conf := r.Groups.Config()
	more, by := conf.Profiles[c.Profile].HasMore(), conf.RepoRights
	may, all := map[string]bool{}, true
	rules := r.Groups.chatRules(c)
	for _, n := range repos {
		may[n] = c.Admin || slices.ContainsFunc(rules, func(x allow.Rule) bool {
			if x.Repos == nil { // the check of the file wants them where nobody else says it
				return !more || by != ""
			}
			return allow.Has(x.Repos, n)
		})
		all = all && may[n]
	}
	if by == "" {
		if all && !more {
			return nil, true
		}
		return may, true
	}
	who := ext.Person{Login: c.Owner, Admin: c.Admin}
	for _, g := range r.Groups.Of(tailnet.Who{Login: c.Owner, StableID: c.Device, Shared: c.Shared}) {
		who.Groups = append(who.Groups, g.Name)
	}
	said, known := r.ask(ctx, by, who, repos)
	for n := range may {
		may[n] = may[n] && said[n]
	}
	return may, known
}

func (r *RepoRights) ask(ctx context.Context, by string, who ext.Person, repos []string) (map[string]bool, bool) {
	now := time.Now
	if r.clock != nil {
		now = r.clock
	}
	key := strings.Join([]string{by, strings.ToLower(who.Login), map[bool]string{true: "admin"}[who.Admin], strings.Join(who.Groups, ","), strings.Join(repos, "\n")}, "\x00")
	r.mu.Lock()
	if r.asked == nil {
		r.asked = map[string]*asked{}
	}
	a := r.asked[key]
	if a == nil {
		if len(r.asked) >= maxAsked {
			clear(r.asked) // they are asked again
		}
		a = &asked{}
		r.asked[key] = a
	}
	r.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if now().Before(a.until) {
		return a.may, a.known
	}
	may, err := map[string]bool(nil), error(nil)
	if len(repos) > 0 {
		may, err = r.Ask(ctx, by, who, repos)
	}
	if err != nil {
		if ctx.Err() != nil { // the chat's end, not the extension's
			return nil, false
		}
		r.Log("repo_rights: the extension %s does not say what %s may read, so they read none: %v", by, who.Login, err)
		a.may, a.known, a.until = nil, false, now().Add(keepFailed)
		return nil, false
	}
	a.may, a.known, a.until = may, true, now().Add(keepRead)
	return may, true
}
