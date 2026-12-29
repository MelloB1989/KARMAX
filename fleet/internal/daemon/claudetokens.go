package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/hostctl"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
)

// People's own Claude tokens (docs/CLAUDE-TOKENS.md), one per person: for that
// person's own devpod, and for the fleet when claude_tokens.pool is on. They are
// sealed by the vault in a table of their own, which no route, grant or tool of
// the secrets reaches. openClaudeToken alone opens one to use it, and files each
// use first; the redactor (secretRedactor) opens them to blank them. No value is
// ever in an answer, an error, an event or a log line.

const (
	claudeTokenLife    = 365 * 24 * time.Hour // what Anthropic says of a setup token, from when it was given
	claudeTokenEnding  = 30 * 24 * time.Hour
	claudeTokenEvery   = 6 * time.Hour    // between two checks of one token
	claudeTokenAgain   = 10 * time.Minute // after a check that said nothing
	claudeTokenBack    = 24 * time.Hour   // so long a refused one is checked every claudeTokenAgain: the refusal may be an outage
	claudeTokenConfirm = time.Minute      // a refusal is believed when the next check is refused too
	claudeTokenTries   = 6                // of one person, in claudeTokenWindow
	claudeTokenWindow  = 10 * time.Minute

	claudeTokenPrefix = "claude-token/" // no secret's name has a slash
)

// The states of a person's token, as whoami and the list say them.
const (
	ClaudeTokenNeeded  = "needed"
	ClaudeTokenOK      = "ok"
	ClaudeTokenEndsNow = "ending"
	ClaudeTokenRefused = "refused"
	ClaudeTokenEnded   = "ended"
)

// What a token was opened for.
const (
	viaCheck  = "check"
	viaDevpod = "devpod"
)

var (
	setupToken  = regexp.MustCompile(`^sk-ant-oat[0-9]{2}-[A-Za-z0-9_-]{20,1000}$`)
	mailAddress = regexp.MustCompile(`^[A-Za-z0-9._%+'-]{1,64}@[A-Za-z0-9.-]{1,190}$`)
)

// ClaudeTokenError is a refusal as the API answers it: a client chooses its sentence by Code.
type ClaudeTokenError struct {
	Status int
	Code   string
	Text   string
	Retry  time.Duration // for Retry-After
}

func (e *ClaudeTokenError) Error() string { return e.Text }

var errClaudeTokensOff = &ClaudeTokenError{Status: http.StatusNotFound, Text: "this fleet keeps no Claude tokens (fleet.yaml claude_tokens)"}

var errNoClaudeToken = &ClaudeTokenError{Status: http.StatusNotFound, Code: "no_token", Text: "there is no token under that name"}

func claudeTokenStore(what string) error {
	return &ClaudeTokenError{Status: http.StatusServiceUnavailable, Text: "fleetd cannot " + what + " now; try again in a moment"}
}

// ClaudeTokenInfo is all that is ever said of a token. Without one it has a login and a state.
type ClaudeTokenInfo struct {
	Login      string    `json:"login"`
	State      string    `json:"state"`
	SavedAt    time.Time `json:"saved_at,omitzero"`
	LastGoodAt time.Time `json:"last_good_at,omitzero"`
	ExpiresAt  time.Time `json:"expires_at,omitzero"`
	Account    string    `json:"account,omitempty"` // as the person's client reported it
}

// ClaudeTokenRow is a person's token as an admin sees it.
type ClaudeTokenRow struct {
	ClaudeTokenInfo
	PoolTold bool `json:"pool_told"`
	// Agent logs in with it. AgentWaits: that agent's last render does not have this token yet.
	Agent      string `json:"agent,omitempty"`
	AgentWaits bool   `json:"agent_waits,omitempty"`
}

// ClaudeTokenList is everybody's.
type ClaudeTokenList struct {
	Tokens []ClaudeTokenRow `json:"tokens"`
	// OrgsChecked is false when claude_tokens.orgs is empty: then any account's token is taken.
	OrgsChecked bool `json:"orgs_checked"`
}

type claudeTokens struct {
	reader QuotaReader // SetClaudeTokens

	giving sync.Mutex // held while a token, and who has it as a login, change together; before mu

	mu       sync.Mutex
	tries    map[string][]time.Time
	next     map[string]time.Time // login → not checked before, when it is not the usual time
	denied   map[string]time.Time // login → when a check was first refused, until the next one says it too
	checking bool
	wg       sync.WaitGroup
}

// SetClaudeTokens gives what asks Anthropic of a token.
func (f *Fleet) SetClaudeTokens(r QuotaReader) {
	f.ctokens.reader = r
	f.settleClaudeLogins(time.Now())
}

func claudeLogin(login string) string { return strings.ToLower(strings.TrimSpace(login)) }

// claudeTokenVault is the name a person's token is sealed under: moved to another's row, it does not open.
func claudeTokenVault(login string) string { return claudeTokenPrefix + claudeLogin(login) }

// claudeOrg says an organization, by the id Anthropic answered with, is the company's: any is while none are named.
func claudeOrg(c *config.ClaudeTokens, org string) bool {
	return c == nil || len(c.Orgs) == 0 || org != "" && slices.ContainsFunc(c.Orgs, func(o string) bool { return strings.EqualFold(o, org) })
}

// claudeTokenGood says a token may be used now. Its organization counts as
// the settings are now, not as they were when it was given.
func claudeTokenGood(c *config.ClaudeTokens, t ledger.ClaudeToken, now time.Time) bool {
	return t.Refused.IsZero() && now.Before(t.Expires) && claudeOrg(c, t.Org)
}

func claudeTokenState(c *config.ClaudeTokens, t ledger.ClaudeToken, now time.Time) string {
	switch {
	case !now.Before(t.Expires):
		return ClaudeTokenEnded
	case !t.Refused.IsZero(), !claudeOrg(c, t.Org):
		return ClaudeTokenRefused
	case c != nil && c.Pool && !t.PoolTold: // the person is told first that it does shared work too
		return ClaudeTokenNeeded
	case t.Expires.Sub(now) <= claudeTokenEnding:
		return ClaudeTokenEndsNow
	}
	return ClaudeTokenOK
}

func (f *Fleet) claudeTokenInfo(t ledger.ClaudeToken, now time.Time) ClaudeTokenInfo {
	sec := func(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }
	return ClaudeTokenInfo{Login: t.Login, State: claudeTokenState(f.cfg.ClaudeTokens, t, now),
		SavedAt: sec(t.Saved), LastGoodAt: sec(t.Good), ExpiresAt: sec(t.Expires), Account: t.Account}
}

// ClaudeTokenOf is what a person is told of their own token.
func (f *Fleet) ClaudeTokenOf(login string, now time.Time) (ClaudeTokenInfo, error) {
	if f.cfg.ClaudeTokens == nil {
		return ClaudeTokenInfo{}, errClaudeTokensOff
	}
	t, _, err := f.db.ClaudeToken(login)
	if errors.Is(err, ledger.ErrNoClaudeToken) {
		return ClaudeTokenInfo{Login: claudeLogin(login), State: ClaudeTokenNeeded}, nil
	}
	if err != nil {
		f.Log("claude token of %s: %v", claudeLogin(login), err)
		return ClaudeTokenInfo{}, claudeTokenStore("read its ledger")
	}
	return f.claudeTokenInfo(t, now), nil
}

// ClaudeTokenAsks is what GET /v1/whoami tells a person: state is "" when no
// client is to ask them for a token, or when that cannot be said now.
func (f *Fleet) ClaudeTokenAsks(login string, now time.Time) (state string, pool bool) {
	c := f.cfg.ClaudeTokens
	if c == nil {
		return "", false
	}
	if c.Required {
		if i, err := f.ClaudeTokenOf(login, now); err == nil {
			state = i.State
		}
	}
	return state, c.Pool
}

// ClaudeTokenList is for an admin: also when the fleet keeps tokens no more, so that those left can be removed.
func (f *Fleet) ClaudeTokenList(now time.Time) (ClaudeTokenList, error) {
	c := f.cfg.ClaudeTokens
	out := ClaudeTokenList{Tokens: []ClaudeTokenRow{}, OrgsChecked: c != nil && len(c.Orgs) > 0}
	ts, err := f.db.ClaudeTokens()
	if err != nil {
		f.Log("claude tokens: %v", err)
		return out, claudeTokenStore("read its ledger")
	}
	ls, err := f.db.ClaudeLogins()
	if err != nil {
		f.Log("claude tokens: %v", err)
		return out, claudeTokenStore("read its ledger")
	}
	agent := map[string]string{}
	for _, l := range ls {
		agent[l.Login] = l.Agent
	}
	for _, t := range ts {
		row := ClaudeTokenRow{ClaudeTokenInfo: f.claudeTokenInfo(t, now), PoolTold: t.PoolTold, Agent: agent[t.Login]}
		if row.Agent != "" {
			given, err := hostctl.GivenLogin(f.cfg, row.Agent)
			rendered, unread := hostctl.RenderedLogin(f.cfg, row.Agent)
			row.AgentWaits = err != nil || unread != nil || given != rendered
			if given == "" && err == nil { // the settings do not let it have the token now
				row.Agent, row.AgentWaits = "", false
			}
		}
		out.Tokens = append(out.Tokens, row)
	}
	return out, nil
}

// triedClaudeToken counts a person's try, and says how long to wait when there were too many.
func (f *Fleet) triedClaudeToken(login string, now time.Time) time.Duration {
	k := &f.ctokens
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.tries == nil {
		k.tries = map[string][]time.Time{}
	}
	for who, at := range k.tries {
		at = slices.DeleteFunc(at, func(t time.Time) bool { return now.Sub(t) >= claudeTokenWindow || t.After(now) })
		if k.tries[who] = at; len(at) == 0 {
			delete(k.tries, who)
		}
	}
	if at := k.tries[login]; len(at) >= claudeTokenTries {
		return at[0].Add(claudeTokenWindow).Sub(now)
	}
	k.tries[login] = append(k.tries[login], now)
	return 0
}

// PutClaudeToken checks a person's token with Anthropic and keeps it, in place
// of the one before, only when all is well. login is who the tailnet says is
// asking; account is what their client says of itself, and is only shown.
func (f *Fleet) PutClaudeToken(ctx context.Context, login, value, account string, poolTold bool, now time.Time) (ClaudeTokenInfo, error) {
	c := f.cfg.ClaudeTokens
	if c == nil || f.ctokens.reader == nil {
		return ClaudeTokenInfo{}, errClaudeTokensOff
	}
	login = claudeLogin(login)
	if value = strings.TrimSpace(value); !setupToken.MatchString(value) {
		return ClaudeTokenInfo{}, &ClaudeTokenError{Status: http.StatusBadRequest, Code: "bad_token", Text: "this is no Claude setup token"}
	}
	if account = strings.TrimSpace(account); !mailAddress.MatchString(account) || strings.Contains(account, "sk-ant-") {
		account = ""
	}
	if wait := f.triedClaudeToken(login, now); wait > 0 {
		return ClaudeTokenInfo{}, &ClaudeTokenError{Status: http.StatusTooManyRequests, Text: "too many tries: wait a moment", Retry: wait}
	}
	// Sealed first: a token that cannot be kept is not tried either.
	sealed, err := f.vault.Seal(claudeTokenVault(login), []byte(value))
	if err != nil {
		f.Log("claude token of %s: it cannot be sealed: %v", login, err)
		return ClaudeTokenInfo{}, claudeTokenStore("keep a token")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	r, err := f.ctokens.reader.Read(ctx, value)
	if err := f.claudeTokenVerdict(login, r, err); err != nil {
		return ClaudeTokenInfo{}, err
	}
	t := ledger.ClaudeToken{Login: login, Account: account, Org: r.Org, PoolTold: poolTold, Saved: now, Good: now, Expires: now.Add(claudeTokenLife), Checked: now}
	if err := f.keepClaudeToken(t, sealed, value, now); err != nil {
		f.Log("claude token of %s: it cannot be stored: %v", login, err)
		return ClaudeTokenInfo{}, claudeTokenStore("keep a token")
	}
	k := &f.ctokens
	k.mu.Lock()
	delete(k.next, login)
	delete(k.denied, login)
	k.mu.Unlock()
	f.Log("claude token of %s: saved", login)
	if f.devpods != nil {
		f.devpods.Renew(login)
	}
	return f.claudeTokenInfo(t, now), nil
}

func (f *Fleet) keepClaudeToken(t ledger.ClaudeToken, sealed []byte, value string, now time.Time) error {
	f.ctokens.giving.Lock()
	defer f.ctokens.giving.Unlock()
	if err := f.db.PutClaudeToken(t, sealed); err != nil {
		return err
	}
	f.loginReplaced(t, value, now)
	return nil
}

func (f *Fleet) dropClaudeToken(login, by string, now time.Time) error {
	f.ctokens.giving.Lock()
	defer f.ctokens.giving.Unlock()
	if err := f.db.RemoveClaudeToken(login); err != nil {
		return err
	}
	f.loginRemoved(login, by, now)
	return nil
}

// claudeTokenVerdict is what a check says of a token: nil, it may be kept.
func (f *Fleet) claudeTokenVerdict(login string, r quotaprobe.Reading, err error) error {
	away := &ClaudeTokenError{Status: http.StatusBadGateway, Code: "claude_away", Text: "Claude cannot be reached to check the token"}
	switch {
	case errors.Is(err, quotaprobe.ErrDenied):
		return &ClaudeTokenError{Status: http.StatusUnprocessableEntity, Code: "refused", Text: "Claude did not accept this token"}
	case err != nil:
		f.Log("claude token of %s: it could not be checked: %v", login, err) // quotaprobe has neither the token nor the answer in it
		return away
	case r.Status != http.StatusOK && r.Status != http.StatusTooManyRequests:
		f.Log("claude token of %s: it could not be checked: HTTP %d", login, r.Status)
		return away
	}
	if !claudeOrg(f.cfg.ClaudeTokens, r.Org) {
		if r.Org == "" {
			f.Log("claude token of %s: Anthropic's answer names no organization, so claude_tokens.orgs cannot be checked", login)
			return away
		}
		return &ClaudeTokenError{Status: http.StatusForbidden, Code: "wrong_account", Text: "this token is of an account that is not the company's"}
	}
	return nil
}

// RemoveClaudeToken ends all use of a person's token at once, for an admin: it
// is gone before anything else is done, and what has it is ended.
func (f *Fleet) RemoveClaudeToken(ctx context.Context, login, by string) error {
	login = claudeLogin(login)
	if err := f.dropClaudeToken(login, by, time.Now()); errors.Is(err, ledger.ErrNoClaudeToken) {
		return errNoClaudeToken
	} else if err != nil {
		f.Log("claude token of %s: it cannot be removed: %v", login, err)
		return claudeTokenStore("remove a token")
	}
	f.Log("claude token of %s: removed by %s", login, by)
	if f.devpods != nil {
		chats, err := f.devpods.EndOwn(context.WithoutCancel(ctx), login)
		if err != nil { // the manager goes on trying (mind)
			f.Log("devpod of %s: it has a token that was removed, and is ended as soon as it can be: %v", login, err)
		}
		for _, chat := range chats {
			f.logErr("the record of chat "+chat, f.db.AddDevpodAccess(chat, api.Record{Time: time.Now(), Login: by, How: api.Ended}))
		}
	}
	return nil
}

// openClaudeToken is the one way to a token's value. The use is filed first: no record, no value.
func (f *Fleet) openClaudeToken(login, task, via string, now time.Time) (string, ledger.ClaudeToken, error) {
	t, sealed, err := f.db.ClaudeToken(login)
	if err != nil {
		return "", t, err
	}
	if err := f.db.AddClaudeTokenUse(ledger.ClaudeTokenUse{At: now, Login: login, Task: task, Via: via}); err != nil {
		return "", t, fmt.Errorf("its use could not be recorded: %w", err)
	}
	v, err := f.vault.Open(claudeTokenVault(login), sealed)
	return string(v), t, err
}

// ownToken is what a devpod's manager asks of its person.
func (f *Fleet) ownToken(login string) devpods.Own {
	t, _, err := f.db.ClaudeToken(login)
	switch {
	case errors.Is(err, ledger.ErrNoClaudeToken):
		return devpods.OwnNone
	case err != nil:
		return devpods.OwnUnknown
	case f.cfg.ClaudeTokens == nil || !claudeTokenGood(f.cfg.ClaudeTokens, t, time.Now()):
		return devpods.OwnNo
	}
	return devpods.OwnYes
}

// devpodToken is a person's token for their own devpod, "" when it cannot be had.
func (f *Fleet) devpodToken(login string) string {
	if f.ownToken(login) != devpods.OwnYes {
		return ""
	}
	now := time.Now()
	v, t, err := f.openClaudeToken(login, "", viaDevpod, now)
	if err != nil {
		f.Log("claude token of %s: it cannot be opened for their devpod: %v", login, err)
		return ""
	}
	if !claudeTokenGood(f.cfg.ClaudeTokens, t, now) {
		return ""
	}
	return v
}

// doubtClaudeToken has a token checked at the next tick: a turn failed on it.
func (f *Fleet) doubtClaudeToken(login string) {
	k := &f.ctokens
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.next == nil {
		k.next = map[string]time.Time{}
	}
	if _, soon := k.next[login]; !soon {
		k.next[login] = time.Time{}
	}
}

// checkClaudeTokens asks Anthropic, in the background, of each token that is due.
func (f *Fleet) checkClaudeTokens(now time.Time) {
	k := &f.ctokens
	if f.cfg.ClaudeTokens == nil || k.reader == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.checking {
		return
	}
	k.checking = true
	k.wg.Go(func() {
		defer func() { k.mu.Lock(); k.checking = false; k.mu.Unlock() }()
		ts, err := f.db.ClaudeTokens()
		if err != nil {
			f.Log("claude tokens: %v", err)
			return
		}
		for _, t := range ts {
			k.mu.Lock()
			due, set := k.next[t.Login]
			k.mu.Unlock()
			if !set {
				due = t.Checked.Add(claudeTokenEvery)
				if !t.Refused.IsZero() && now.Sub(t.Refused) < claudeTokenBack {
					due = t.Checked.Add(claudeTokenAgain)
				}
				if t.Refused.IsZero() && t.Org == "" && !claudeOrg(f.cfg.ClaudeTokens, "") {
					due = t.Checked // taken before orgs were named, and Anthropic did not say whose it is
				}
			}
			if now.Before(due) && !t.Checked.After(now) || !now.Before(t.Expires) {
				continue
			}
			f.checkClaudeToken(t.Login, now)
		}
	})
}

func (f *Fleet) checkClaudeToken(login string, now time.Time) {
	k := &f.ctokens
	again := func(at time.Time) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.next == nil {
			k.next = map[string]time.Time{}
		}
		if k.next[login] = at; at.IsZero() {
			delete(k.next, login)
		}
	}
	v, t, err := f.openClaudeToken(login, "", viaCheck, now)
	if err != nil {
		f.Log("claude token of %s: it cannot be opened: %v", login, err)
		again(now.Add(claudeTokenAgain))
		return
	}
	ctx, cancel := context.WithTimeout(f.bgCtx(), 25*time.Second)
	defer cancel()
	r, err := k.reader.Read(ctx, v)
	var no *ClaudeTokenError
	switch err := f.claudeTokenVerdict(login, r, err); {
	case err == nil:
		t.Good, t.Refused, t.Org = now, time.Time{}, r.Org
	case errors.As(err, &no) && no.Status == http.StatusBadGateway:
		again(now.Add(claudeTokenAgain))
		return
	default:
		k.mu.Lock()
		first, seen := k.denied[login]
		if k.denied == nil {
			k.denied = map[string]time.Time{}
		}
		if !seen {
			k.denied[login] = now
		}
		k.mu.Unlock()
		if t.Refused.IsZero() && (!seen || now.Sub(first) < claudeTokenConfirm) {
			again(now.Add(claudeTokenConfirm))
			return
		}
		if t.Refused.IsZero() {
			t.Refused = now
			f.Log("claude token of %s: Anthropic takes it no more (%s)", login, no.Code)
		}
	}
	t.Checked = now
	if err := f.db.ClaudeTokenChecked(t); err != nil {
		f.Log("claude token of %s: %v", login, err)
	}
	k.mu.Lock()
	delete(k.denied, login)
	k.mu.Unlock()
	again(time.Time{})
}
