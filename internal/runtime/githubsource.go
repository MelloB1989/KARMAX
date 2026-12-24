package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	ghconn "github.com/MelloB1989/karmax/internal/connectors/github"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/integration"
	"github.com/MelloB1989/karmax/internal/integrations"
	"github.com/MelloB1989/karmax/internal/sources"
	sourcegh "github.com/MelloB1989/karmax/internal/sources/github"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// The GitHub source, wired: every login the gh CLI holds is polled for
// notifications, each new thread reaches the agent as a webhook.fired event on
// route github:<login>, and the github.* tools act as whichever login the work
// belongs to. See internal/sources/github and internal/connectors/github/act.go.
//
//	KARMAX_SOURCE_GITHUB=off  stops the polling; the acting tools stay

// githubSourceOn reports whether the GitHub source polls.
func githubSourceOn(getenv func(string) string) bool {
	return !strings.EqualFold(strings.TrimSpace(getenv("KARMAX_SOURCE_GITHUB")), "off")
}

// registerGitHubSource registers the acting tools and, unless switched off,
// the polling loop. Called before agents bind their tools.
func registerGitHubSource(getenv func(string) string, s *store.Store, b *bus.Log, toolReg *tools.Registry,
	integrationReg *integration.Registry, agentID string, log *zap.Logger) {
	logins := integrations.GhLogins()
	registerGitHubTools(toolReg, gitHubActor(logins, recordSentAs(s, agentID)))

	if !githubSourceOn(getenv) {
		log.Info("github source is off (KARMAX_SOURCE_GITHUB=off)")
		return
	}
	poller := &sourcegh.Poller{
		Logins:  logins,
		KV:      sourcegh.KV{Get: s.KVGet, Set: s.KVSet},
		Publish: func(e sources.Event) error { return b.Publish(e.BusEvent(agentID)) },
		// KARMAX_GITHUB_SCOPE limits an account's events to the repositories
		// the operator cares about: "login=owner/glob,owner/glob;login=…".
		Scope: sourcegh.ParseScope(getenv("KARMAX_GITHUB_SCOPE")),
		// KARMAX_GITHUB_OWN_ONLY, same form: there only the account's own PRs, issues and runs are events.
		OwnOnly: sourcegh.ParseScope(getenv("KARMAX_GITHUB_OWN_ONLY")),
	}
	if len(poller.Scope) > 0 || len(poller.OwnOnly) > 0 {
		log.Info("github source scoped", zap.Any("scope", poller.Scope), zap.Any("own_only", poller.OwnOnly))
	}
	loopkit.Register(loopkit.Loop{
		Name: "github-source",
		Description: "Every few minutes reads the notifications of every GitHub account gh is logged in to and hands each " +
			"new or updated thread to the agent as an event on that account: review requests, mentions, assignments, " +
			"security alerts and failing runs marked urgent. Never marks anything read.",
		Schedule: loopkit.Every("3m"),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			return githubTick(ctx, k.Logf, poller, logins, integrationReg, nil)
		},
	})
}

// githubTick polls once. A login seen for the first time gets a health row,
// and a failing one has its row re-checked now, so health shows it before the
// next half-hourly sweep does.
func githubTick(ctx context.Context, logf func(string, ...any), p *sourcegh.Poller, logins ghconn.Logins,
	reg *integration.Registry, hc *http.Client) error {
	if !ghInstalled() {
		// No gh, no source: the gh health row says so, and a loop failing
		// every three minutes would only repeat it as alerts.
		return nil
	}
	res, err := p.Tick(ctx)
	var failing []string
	for _, a := range res.Accounts {
		id := "gh:" + a.Account
		if reg != nil {
			if _, ok := reg.Get(id); !ok {
				integrations.RegisterGitHubLogin(reg, logins, a.Login, hc)
			}
		}
		if a.Err != nil {
			failing = append(failing, a.Account+" ("+a.Err.Error()+")")
			if reg != nil {
				reg.Check(ctx, id)
			}
		}
	}
	if n := res.Published(); n > 0 || len(failing) > 0 {
		line := fmt.Sprintf("github-source: %d event(s) from %d account(s)", n, len(res.Accounts))
		if len(failing) > 0 {
			line += "; not readable: " + strings.Join(failing, "; ")
		}
		logf("%s", line)
	}
	return err
}

// ghInstalled reports whether this host has the gh CLI. A var so a test can
// play a host without it.
var ghInstalled = func() bool {
	_, err := exec.LookPath(hostpaths.Gh())
	return err == nil
}

// gitHubActor acts as the operator's gh logins, telling sent what it did.
func gitHubActor(logins ghconn.Logins, sent tools.SentRecorder) *ghconn.Actor {
	return &ghconn.Actor{Logins: logins, Sent: sent}
}

// registerGitHubTools adds the acting tools to the registry; an agent is
// granted them with `github.*` in its tools.
func registerGitHubTools(reg *tools.Registry, actor *ghconn.Actor) {
	for _, t := range actor.Tools() {
		reg.Register(selfCredentialedTool{t})
	}
}

// selfCredentialedTool runs a connectorkit tool that finds its own
// credentials, as the gh-backed GitHub tools do.
type selfCredentialedTool struct{ t connectorkit.Tool }

func (s selfCredentialedTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: s.t.Name, StartsNothing: s.t.StartsNothing, Description: s.t.Description, Parameters: comms.RepeatParam(s.t.Name, s.t.Parameters)}
}

func (s selfCredentialedTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	ctx, input = comms.AskedAgain(ctx, s.t.Name, input)
	out, err := s.t.Call(ctx, connectorkit.Credentials{}, input)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	return tools.SuccessResult(out), nil
}
