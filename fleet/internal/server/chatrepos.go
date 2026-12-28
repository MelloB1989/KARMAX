package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/exthost"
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
	// Runs is exthost.Hosts.Runs: nil once the extension has started.
	Runs func(extension string) error
	Log  func(format string, a ...any)

	by     string // the extension that is asked, as fleetd started with it
	broken bool   // fleetd started with a file that could not be read
	told   string // mu: the repo_rights that waits for a restart
	held   string // mu: the hold that was logged last

	clock func() time.Time // time.Now but in tests
	mu    sync.Mutex
	asked map[string]*repoAsk
}

// Started has the rights be asked for as the file said when fleetd started:
// extensions start only then, so a repo_rights that came later would be a no to
// everything. good says that the file could be read. It is called once, before
// the chats run.
func (r *RepoRights) Started(by string, good bool) {
	if !good {
		by = "" // what a broken file says is nothing
	}
	r.by, r.broken = by, !good
}

// Hold is agentchat.Manager's: why chats wait, "" when they do not. A right that
// cannot be asked for at all stops them, for a no would cost them what they
// have. It is asked before each turn: an extension starts behind fleetd, and may
// fail long after fleetd is up.
func (r *RepoRights) Hold() string {
	why := ""
	switch {
	case r.by != "":
		if err := r.Runs(r.by); errors.Is(err, exthost.ErrStarting) {
			why = "who may read which repo cannot be asked yet: the extension that repo_rights names is starting"
		} else if err != nil {
			why = "who may read which repo cannot be asked: the extension that repo_rights names does not run"
		}
	case r.broken && r.Groups.Config().RepoRights != "":
		why = "who may read which repo cannot be asked until fleetd is restarted: it started with a broken customize.yaml"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if why != r.held && why != "" {
		r.Log("chats wait: %s", why)
	}
	r.held = why
	return why
}

// waits says once that a changed repo_rights is not in force yet.
func (r *RepoRights) waits(now string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now != r.by && now != r.told {
		r.Log("repo_rights is %q now, and fleetd started with %q: it changes when fleetd is restarted", now, r.by)
	}
	r.told = now
}

// repoAsk is one question, for all who have it at once.
type repoAsk struct {
	mu    sync.Mutex
	until time.Time
	may   map[string]bool
	known bool
}

// Reads is agentchat.Manager's. An entry's repos are read from the file each
// time; what the extension said is kept for a while.
func (r *RepoRights) Reads(ctx context.Context, c agentchat.Chat, repos []string) (map[string]bool, bool) {
	conf := r.Groups.Config()
	p, by := conf.Profiles[c.Profile], r.by
	more := p.HasMore()
	r.waits(conf.RepoRights)
	may, all := map[string]bool{}, true
	rules := r.Groups.chatRules(c)
	for _, n := range repos {
		may[n] = c.Admin || slices.ContainsFunc(rules, func(x allow.Rule) bool {
			if x.Repos == nil { // the check of the file wants them where nobody else says it
				// A repo_rights that waits for a restart leaves the start as it was, and opens nothing more.
				return !more || by != "" || slices.Contains(p.Repos, n)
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
		r.asked = map[string]*repoAsk{}
	}
	a := r.asked[key]
	if a == nil {
		if len(r.asked) >= maxAsked {
			clear(r.asked) // they are asked again
		}
		a = &repoAsk{}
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
		if ctx.Err() != nil || r.Runs != nil && r.Runs(by) != nil || errors.Is(err, exthost.ErrStarting) {
			// The chat's end, or an extension that does not run (yet): it is kept for
			// nobody, for the turn that starts once it runs would take it for a no.
			return nil, false
		}
		r.Log("repo_rights: the extension %s does not say what %s may read, so they read none: %v", by, who.Login, err)
		a.may, a.known, a.until = nil, false, now().Add(keepFailed)
		return nil, false
	}
	a.may, a.known, a.until = may, true, now().Add(keepRead)
	return may, true
}
