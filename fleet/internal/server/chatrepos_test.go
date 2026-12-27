package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
)

const repoGroups = `groups:
  developers:
    logins: [ada@example.com]
    allow:
      - {api: agents.chat, profiles: [help], repos: [web, "api*"]}
      - {api: agents.chat, profiles: [other], repos: ["*"]}
  readers:
    domain: example.org
    allow: [{api: agents.chat, profiles: [plain]}]
profiles:
  help: {agents: [agent-07], repos: [web], more_repos: {names: ["*"]}}
  other: {agents: [agent-07], repos: [web]}
  plain: {agents: [agent-07], repos: [web]}
`

func TestWhoReadsWhichRepoByTheFile(t *testing.T) {
	m := newMemberRig(t, repoGroups)
	r := &RepoRights{Groups: m.g, Log: t.Logf}
	all := []string{"web", "api", "api-docs", "infra"}
	for _, x := range []struct {
		who     agentchat.Chat
		may     []string
		nothing bool // nobody has to be asked: all of it
	}{
		{agentchat.Chat{Owner: "ada@example.com", Profile: "help"}, []string{"web", "api", "api-docs"}, false},
		{agentchat.Chat{Owner: "ada@example.com", Profile: "other"}, nil, true},
		{agentchat.Chat{Owner: "sam@example.org", Profile: "plain"}, nil, true},
		{agentchat.Chat{Owner: "sam@example.org", Profile: "help"}, []string{}, false},
		{agentchat.Chat{Owner: "eve@example.net", Profile: "help"}, []string{}, false},
		{agentchat.Chat{Owner: "op@example.net", Profile: "help", Admin: true}, all, false},
	} {
		may, known := r.Reads(t.Context(), x.who, all)
		if !known || (may == nil) != x.nothing {
			t.Errorf("%s of %s: %v %v", x.who.Owner, x.who.Profile, may, known)
			continue
		}
		n := 0
		for _, repo := range x.may {
			if !may[repo] {
				t.Errorf("%s of %s may not read %s", x.who.Owner, x.who.Profile, repo)
			}
		}
		for _, yes := range may {
			if yes {
				n++
			}
		}
		if n != len(x.may) {
			t.Errorf("%s of %s: %v", x.who.Owner, x.who.Profile, may)
		}
	}
}

func TestWhoReadsWhichRepoByAnExtension(t *testing.T) {
	m := newMemberRig(t, "extensions: {who: {}}\nrepo_rights: who\n"+repoGroups)
	now := time.Now()
	var asked []ext.Person
	says, fails := map[string]bool{"web": true, "api": true, "infra": true}, error(nil)
	var mu sync.Mutex
	r := &RepoRights{Groups: m.g, Log: t.Logf, clock: func() time.Time { return now },
		Ask: func(_ context.Context, name string, who ext.Person, repos []string) (map[string]bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if asked = append(asked, who); name != "who" || len(repos) != 3 {
				t.Errorf("asked %s about %q", name, repos)
			}
			return says, fails
		}}
	repos := []string{"web", "api", "infra"}
	ada := agentchat.Chat{Owner: "ada@example.com", Profile: "help"}
	read := func(c agentchat.Chat) map[string]bool {
		may, known := r.Reads(t.Context(), c, repos)
		if known != (fails == nil) {
			t.Errorf("known: %v with %v", known, fails)
		}
		return may
	}
	// The entry's own repos hold beside it: both must say yes.
	if may := read(ada); !may["web"] || !may["api"] || may["infra"] {
		t.Errorf("%v", may)
	}
	if len(asked) != 1 || asked[0].Login != "ada@example.com" || len(asked[0].Groups) != 1 || asked[0].Groups[0] != "developers" || asked[0].Admin {
		t.Errorf("asked as %+v", asked)
	}
	// Kept for five minutes, for this person alone.
	says = map[string]bool{"web": true}
	now = now.Add(4 * time.Minute)
	if may := read(ada); !may["api"] || len(asked) != 1 {
		t.Errorf("%v, asked %d times", may, len(asked))
	}
	admin := agentchat.Chat{Owner: "op@example.net", Profile: "help", Admin: true}
	if may := read(admin); may["api"] || !may["web"] || len(asked) != 2 || !asked[1].Admin {
		t.Errorf("an admin is asked about like everybody: %v, %+v", may, asked)
	}
	now = now.Add(time.Minute)
	if may := read(ada); may["api"] || !may["web"] || len(asked) != 3 {
		t.Errorf("%v, asked %d times", may, len(asked))
	}
	// No answer is a no, and is asked again soon.
	now, fails = now.Add(6*time.Minute), errors.New("no route")
	if may := read(ada); may["web"] || may["api"] {
		t.Errorf("%v", may)
	}
	read(ada)
	if len(asked) != 4 {
		t.Errorf("asked %d times", len(asked))
	}
	now, fails = now.Add(keepFailed), nil
	if may := read(ada); !may["web"] {
		t.Errorf("%v", may)
	}
	// Many at once are one question.
	now = now.Add(time.Hour)
	n := len(asked)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { r.Reads(t.Context(), ada, repos) })
	}
	wg.Wait()
	if len(asked) != n+1 {
		t.Errorf("asked %d times for one question", len(asked)-n)
	}
}
