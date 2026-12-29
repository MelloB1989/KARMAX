package daemon

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hostctl"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// A person's Claude token as the fixed login of one agent, at an admin's word
// (docs/CLAUDE-TOKENS.md). The ledger says who has whose; fleetd puts the value
// where the render finds it (hostctl.GiveLogin), and the agent has it from the
// next render and up on, as it has a login of its own.

const viaAgent = "agent"

func loginConflict(format string, args ...any) error {
	return &ClaudeTokenError{Status: http.StatusConflict, Text: fmt.Sprintf(format, args...)}
}

// mayLogIn is nil when a token may be an agent's login: its owner was told, and it is the company's.
func (f *Fleet) mayLogIn(t ledger.ClaudeToken) error {
	switch {
	case f.cfg.ClaudeTokens == nil:
		return errClaudeTokensOff
	case !t.PoolTold:
		return loginConflict("%s was not told that the token does shared work too (pool_told): set claude_tokens.pool, and they are asked", t.Login)
	case !claudeOrg(f.cfg.ClaudeTokens, t.Org):
		return loginConflict("the token of %s is of no organization in claude_tokens.orgs", t.Login)
	}
	return nil
}

// loginAgent is nil when an agent may have a person's token: one of the fleet's
// own with an account to itself, for its windows are kept by the account.
func (f *Fleet) loginAgent(agent string) error {
	a, ok := f.cfg.Agents[agent]
	if !ok {
		return &ClaudeTokenError{Status: http.StatusBadRequest, Text: "there is no agent under that name in fleet.yaml"}
	}
	if a.Sandbox {
		return loginConflict("%s is a sandbox, which guests work in: a person's token does not go there", agent)
	}
	if o := f.cfg.Orchestrator; a.Account == o.Name {
		return loginConflict("%s shares its account with the orchestrator: give it an account of its own in fleet.yaml first", agent)
	}
	for n, other := range f.cfg.Agents {
		if n != agent && other.Account == a.Account {
			return loginConflict("%s shares the account %s with %s: give it an account of its own in fleet.yaml first", agent, a.Account, n)
		}
	}
	return nil
}

// sameLogin is nil when no other agent, nor the orchestrator, logs in with a
// value: given to it, rendered for it or its own in the env file. Nobody hears the value.
func (f *Fleet) sameLogin(agent, value string) error {
	env, err := outbound.ReadEnv(f.cfg.EnvFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // no file holds no token
		f.Log("env file: %v", err)
		return claudeTokenStore("read the agents' logins")
	}
	is := func(v string) bool {
		return subtle.ConstantTimeCompare([]byte(strings.TrimSpace(v)), []byte(value)) == 1
	}
	no := func(n string) error {
		return loginConflict("%s logs in with the same token, and a token serves one agent: give %s another one, or take it from %s first, and run %s", n, agent, n, howToRoll)
	}
	for _, n := range f.cfg.AgentNames() {
		if n == agent {
			continue
		}
		given, err := hostctl.GivenLogin(f.cfg, n)
		if err != nil {
			f.Log("the login given to %s: %v", n, err)
			return claudeTokenStore("read the agents' logins")
		}
		rendered, err := hostctl.RenderedLogin(f.cfg, n)
		if err != nil {
			f.Log("the login rendered for %s: %v", n, err)
			return claudeTokenStore("read the agents' logins")
		}
		if is(given) || is(rendered) || is(env[f.cfg.Agents[n].TokenEnv]) {
			return no(n)
		}
	}
	o := f.cfg.Orchestrator
	rendered, err := hostctl.RenderedLogin(f.cfg, o.Container)
	if err != nil {
		f.Log("the login rendered for %s: %v", o.Name, err)
		return claudeTokenStore("read the agents' logins")
	}
	if is(rendered) || is(env[o.TokenEnv]) {
		return no(o.Name)
	}
	return nil
}

// GiveClaudeToken makes a person's token the login of an agent from the next render and up on.
func (f *Fleet) GiveClaudeToken(login, agent, by string, now time.Time) error {
	login = claudeLogin(login)
	if f.cfg.ClaudeTokens == nil {
		return errClaudeTokensOff
	}
	if err := f.loginAgent(agent); err != nil {
		return err
	}
	k := &f.ctokens
	k.giving.Lock()
	defer k.giving.Unlock()
	t, _, err := f.db.ClaudeToken(login)
	if errors.Is(err, ledger.ErrNoClaudeToken) {
		return errNoClaudeToken
	}
	if err != nil {
		f.Log("claude token of %s: %v", login, err)
		return claudeTokenStore("read its ledger")
	}
	if err := f.mayLogIn(t); err != nil {
		return err
	}
	if !claudeTokenGood(f.cfg.ClaudeTokens, t, now) {
		return loginConflict("the token of %s is %s", login, claudeTokenState(f.cfg.ClaudeTokens, t, now))
	}
	has, err := f.db.ClaudeLogins()
	if err != nil {
		f.Log("claude tokens: %v", err)
		return claudeTokenStore("read its ledger")
	}
	for _, l := range has {
		switch {
		case l.Login == login && l.Agent != agent:
			return loginConflict("%s has the token of %s already, and a token serves one agent: take it back first", l.Agent, login)
		case l.Agent == agent && l.Login != login:
			return loginConflict("%s has the token of %s: take that back first", agent, l.Login)
		}
	}
	v, _, err := f.openClaudeToken(login, agent, viaAgent, now)
	if err != nil {
		f.Log("claude token of %s: it cannot be opened for %s: %v", login, agent, err)
		return claudeTokenStore("open the token")
	}
	if err := f.sameLogin(agent, v); err != nil {
		return err
	}
	// The ledger first: a value whose agent is not known would be nobody's to take back.
	if err := f.db.PutClaudeLogin(ledger.ClaudeLogin{Agent: agent, Login: login, By: by, At: now}); err != nil {
		f.Log("claude token of %s: %v", login, err)
		return claudeTokenStore("write its ledger")
	}
	if err := hostctl.GiveLogin(f.cfg, agent, v); err != nil {
		f.Log("claude token of %s: it cannot be written for %s: %v", login, agent, err)
		_ = f.db.RemoveClaudeLogin(login)
		return claudeTokenStore("write the login of the agent")
	}
	f.Log("claude token of %s: the login of %s from the next render and up on, by %s", login, agent, by)
	return nil
}

// TakeClaudeToken has the agent that has a person's token log in with its own again, from the next render and up on.
func (f *Fleet) TakeClaudeToken(login, by string) (agent string, err error) {
	login = claudeLogin(login)
	f.ctokens.giving.Lock()
	defer f.ctokens.giving.Unlock()
	if agent, err = f.takeLogin(login); err != nil {
		f.Log("claude token of %s: it cannot be taken back: %v", login, err)
		return "", claudeTokenStore("take back the token")
	}
	if agent == "" {
		return "", &ClaudeTokenError{Status: http.StatusNotFound, Code: "no_token", Text: "no agent has a token of that name"}
	}
	f.checkLeftOut(time.Now())
	f.Log("claude token of %s: %s has it no more from the next render and up on, by %s", login, agent, by)
	return agent, nil
}

// takeLogin takes a person's token out of the next render. The caller holds giving.
func (f *Fleet) takeLogin(login string) (agent string, err error) {
	l, err := f.claudeLoginOf(login)
	if err != nil || l.Agent == "" {
		return "", err
	}
	if err := hostctl.GiveLogin(f.cfg, l.Agent, ""); err != nil {
		return l.Agent, err
	}
	return l.Agent, f.db.RemoveClaudeLogin(login)
}

func (f *Fleet) claudeLoginOf(login string) (ledger.ClaudeLogin, error) {
	ls, err := f.db.ClaudeLogins()
	for _, l := range ls {
		if l.Login == login {
			return l, err
		}
	}
	return ledger.ClaudeLogin{}, err
}

const howToRoll = "`fleetctl render`, then `fleetctl up`"

// loginRemoved takes a removed token from the agent that has it, and tells the
// admins: who removed it, and who had given it. The caller holds giving.
func (f *Fleet) loginRemoved(login, by string, now time.Time) {
	l, err := f.claudeLoginOf(login)
	if err == nil && l.Agent == "" {
		return
	}
	if err == nil {
		_, err = f.takeLogin(login)
	}
	if err != nil {
		f.Log("claude token of %s: removed, and it may still be the login of an agent: %v", login, err)
		f.tellGranter(by, fmt.Sprintf("The Claude token of %s was removed, but fleetd could not take it from the agent that may have it: look in %s, and restart fleetd.", login, hostctl.LoginDir(f.cfg)), now)
		return
	}
	f.checkLeftOut(now)
	text := fmt.Sprintf("The Claude token of %s was removed by %s. It was the login of %s. %s", login, by, l.Agent, f.thenLogsIn(l.Agent))
	f.tellGranter(by, text, now)
	if !strings.EqualFold(l.By, by) {
		f.tellGranter(l.By, text, now)
	}
}

// loginReplaced puts a person's new token in place of the one their agent has. The caller holds giving.
func (f *Fleet) loginReplaced(t ledger.ClaudeToken, value string, now time.Time) {
	l, err := f.claudeLoginOf(t.Login)
	if err != nil {
		f.Log("claude token of %s: replaced, and an agent may still have the one before: %v", t.Login, err)
		return
	}
	if l.Agent == "" {
		return
	}
	text := fmt.Sprintf("%s gave a new Claude token. %s logs in with the one before until you run %s.", t.Login, l.Agent, howToRoll)
	no := f.mayLogIn(t)
	if no == nil {
		no = f.sameLogin(l.Agent, value)
	}
	var why *ClaudeTokenError
	if errors.As(no, &why) && why.Status == http.StatusServiceUnavailable { // not known to be another's: nothing is taken away on a guess
		f.tellGranter(l.By, fmt.Sprintf("%s gave a new Claude token, which fleetd could not compare with the other agents' logins, so %s keeps the one before until you run `fleetctl claude-tokens use %s %s` and then %s.",
			t.Login, l.Agent, t.Login, l.Agent, howToRoll), now)
		return
	}
	if no != nil {
		value = ""
		f.logErr("the login of "+l.Agent, f.db.RemoveClaudeLogin(t.Login))
		text = fmt.Sprintf("%s gave a new Claude token, which %s does not get: %v. ", t.Login, l.Agent, no)
	} else if err = f.db.AddClaudeTokenUse(ledger.ClaudeTokenUse{At: now, Login: t.Login, Task: l.Agent, Via: viaAgent}); err != nil {
		// Its working login is not taken away for a ledger that failed: it keeps the one before.
		f.Log("claude token of %s: its use could not be recorded, so %s keeps the one before: %v", t.Login, l.Agent, err)
		f.tellGranter(l.By, fmt.Sprintf("%s gave a new Claude token, and fleetd could not record its use for %s, so %s keeps the one before until you run `fleetctl claude-tokens use %s %s` and then %s.",
			t.Login, l.Agent, l.Agent, t.Login, l.Agent, howToRoll), now)
		return
	}
	if err := hostctl.GiveLogin(f.cfg, l.Agent, value); err != nil {
		f.Log("claude token of %s: it cannot be written for %s: %v", t.Login, l.Agent, err)
		text = fmt.Sprintf("%s gave a new Claude token, and fleetd could not write it for %s, which has it as its login: see fleetd's log.", t.Login, l.Agent)
	} else if value == "" {
		f.checkLeftOut(now)
		text += f.thenLogsIn(l.Agent)
	}
	f.tellGranter(l.By, text, now)
}

// settleClaudeLogins has what the render finds agree with the ledger and the
// settings, as fleetd starts: it may have stopped between the two, and
// fleet.yaml may be another one. Nothing is taken away while a token cannot be read.
func (f *Fleet) settleClaudeLogins(now time.Time) {
	f.ctokens.giving.Lock()
	defer f.ctokens.giving.Unlock()
	ls, err := f.db.ClaudeLogins()
	if err != nil {
		f.Log("claude tokens: %v", err)
		return
	}
	want := map[string]bool{}
	type lostLogin struct {
		ledger.ClaudeLogin
		why error
	}
	var lost []lostLogin
	for _, l := range ls {
		t, _, err := f.db.ClaudeToken(l.Login)
		if err != nil && !errors.Is(err, ledger.ErrNoClaudeToken) {
			f.Log("claude token of %s: %v", l.Login, err)
			want[l.Agent] = true
			continue
		}
		if err == nil {
			err = f.mayLogIn(t)
		}
		if err == nil {
			err = f.loginAgent(l.Agent)
		}
		if errors.Is(err, ledger.ErrNoClaudeToken) { // a next one is given to an agent anew
			f.logErr("the login of "+l.Agent, f.db.RemoveClaudeLogin(l.Login))
		}
		if err != nil {
			f.Log("claude token of %s: %s does not log in with it from the next render on: %v", l.Login, l.Agent, err)
			if f.PersonsLogin(l.Agent) { // taken away by this start: a later one finds nothing given, and is silent
				lost = append(lost, lostLogin{l, err})
			}
			continue
		}
		want[l.Agent] = true
		v, _, err := f.openClaudeToken(l.Login, l.Agent, viaAgent, now)
		if err == nil {
			err = f.sameLogin(l.Agent, v) // loginReplaced may not have been able to compare it
		}
		if err == nil {
			err = hostctl.GiveLogin(f.cfg, l.Agent, v)
		}
		if err != nil { // the login it had may be none: the admin who gave the token hears it, not the log alone
			f.Log("claude token of %s: the login of %s stays as it was: %v", l.Login, l.Agent, err)
			f.tellGranter(l.By, fmt.Sprintf("As fleetd started, the Claude token of %s was not given to %s, whose login it is: %v. %s keeps the login it had before, which may be none, until this is mended and you run %s.",
				l.Login, l.Agent, err, l.Agent, howToRoll), now)
		}
	}
	given, _ := hostctl.GivenLogins(f.cfg)
	for _, agent := range given {
		if !want[agent] {
			f.logErr("the login given to "+agent, hostctl.GiveLogin(f.cfg, agent, ""))
		}
	}
	f.checkLeftOut(now)
	for _, l := range lost { // the admin who gave the token hears it, not the log alone
		f.tellGranter(l.By, fmt.Sprintf("As fleetd started, %s stopped logging in with the Claude token of %s: %v. %s", l.Agent, l.Login, l.why, f.thenLogsIn(l.Agent)), now)
	}
}

// checkLeftOut holds each agent whose login was taken away and that has no
// other: it is signed out and gets no new task, until a render gave it a login.
// A task that runs on it goes on, on the login its container has.
func (f *Fleet) checkLeftOut(now time.Time) {
	_, taken := hostctl.GivenLogins(f.cfg)
	held := func(agent string) bool { return !f.deadLogin(f.cfg.Agents[agent].Account).Gone.IsZero() }
	var look []string
	for _, n := range f.cfg.AgentNames() {
		if held(n) || slices.Contains(taken, n) {
			look = append(look, n)
		}
	}
	if len(look) == 0 {
		return
	}
	env, err := outbound.ReadEnv(f.cfg.EnvFile)
	if err != nil {
		f.Log("env file: %v", err) // nothing is held or let go on a guess
		return
	}
	for _, n := range look {
		account := f.cfg.Agents[n].Account
		switch out := hostctl.LeftOut(f.cfg, env, n); {
		case out && !held(n):
			f.editLogin(account, func(d *reconcile.DeadLogin) { d.Gone = now })
			f.event(n, "fleet.signed_out", "", map[string]string{"account": account, "why": "its login was taken away"})
			f.Log("%s: the Claude token it logged in with was taken away, and it has no other: it gets no new tasks", n)
		case !out && held(n):
			login, err := hostctl.GivenLogin(f.cfg, n)
			if login == "" {
				login = strings.TrimSpace(env[f.cfg.Agents[n].TokenEnv])
			}
			rendered, unread := hostctl.RenderedLogin(f.cfg, n)
			if err == nil && unread == nil && login != "" && login == rendered {
				f.loginBack(f.bgCtx(), account, func(d *reconcile.DeadLogin) { d.Gone = time.Time{} }, now)
			}
		}
	}
}

// thenLogsIn says what an agent does without the person's token it had, from the next render and up on.
func (f *Fleet) thenLogsIn(agent string) string {
	if env, err := outbound.ReadEnv(f.cfg.EnvFile); err == nil && hostctl.LeftOut(f.cfg, env, agent) {
		return "It has no other login: it gets no new tasks, a task that runs on it goes on, and the render leaves it out until it has one. Its container keeps the old token until then, or until you remove it."
	}
	return "It logs in with that token until you run " + howToRoll + ", and then with its own token_env."
}

// PersonsLogin says that an agent logs in with a person's own token, or will
// from the next render on: no devpod of another person gets that login.
func (f *Fleet) PersonsLogin(agent string) bool {
	v, err := hostctl.GivenLogin(f.cfg, agent)
	return v != "" || err != nil
}

// AgentLogin is the token an agent logs in with: own, unless the last render gave it a person's.
func (f *Fleet) AgentLogin(agent, own string) string {
	if v, err := hostctl.GivenLogin(f.cfg, agent); err == nil && v == "" {
		return own
	}
	if v, err := hostctl.RenderedLogin(f.cfg, agent); err == nil && v != "" {
		return v
	}
	return own
}
