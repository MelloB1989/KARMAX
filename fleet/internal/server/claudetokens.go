package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// ClaudeTokenOps is the daemon's keeping of people's Claude tokens (docs/CLAUDE-TOKENS.md). None of it gives a value back.
type ClaudeTokenOps interface {
	ClaudeTokenOf(login string, now time.Time) (daemon.ClaudeTokenInfo, error)
	ClaudeTokenAsks(login string, now time.Time) (state string, pool bool)
	ClaudeTokenList(now time.Time) (daemon.ClaudeTokenList, error)
	PutClaudeToken(ctx context.Context, login, value, account string, poolTold bool, now time.Time) (daemon.ClaudeTokenInfo, error)
	RemoveClaudeToken(ctx context.Context, login, by string) error
	GiveClaudeToken(login, agent, by string, now time.Time) error
	TakeClaudeToken(login, by string) (agent string, err error)
}

const (
	pathClaudeTokens = "/v1/claude-tokens"
	pathClaudeToken  = pathClaudeTokens + "/me"
	mostClaudeToken  = 4 << 10 // of a PUT's body
)

var errNotYou = &daemon.ClaudeTokenError{Status: http.StatusForbidden, Code: "not_you",
	Text: "fleetd cannot tell who you are from this machine: Claude tokens are taken from a person's own computer on the fleet's tailnet"}

// claudeTokenPath says a request is about people's Claude tokens.
func claudeTokenPath(r *http.Request) bool {
	return r.URL.Path == pathClaudeTokens || strings.HasPrefix(r.URL.Path, pathClaudeTokens+"/")
}

// notAPerson refuses these requests from a machine that stands for nobody: one
// that is shared from another tailnet, or fleetd's own (own), where any session would pass for its owner.
func notAPerson(w http.ResponseWriter, r *http.Request, wh tailnet.Who, own bool) bool {
	if !claudeTokenPath(r) || crossSite(r) || !wh.Shared && !own { // a web page is refused as everywhere
		return false
	}
	writeCoded(w, errNotYou)
	return true
}

// writeCoded answers with the word in "code" by which a client knows a refusal.
func writeCoded(w http.ResponseWriter, e *daemon.ClaudeTokenError) {
	out := map[string]string{"error": e.Text}
	if e.Code != "" {
		out["code"] = e.Code
	}
	if e.Retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(e.Retry.Seconds())))))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(out)
}

// tokenPerson is who asks, by the tailnet's word alone: a member or an admin on a machine of their own.
func tokenPerson(r *http.Request) (*Caller, error) {
	c := callerOf(r)
	if c == nil || c.Login == "" || c.Shared || c.Own {
		return nil, errNotYou
	}
	if c.Role != string(fleetapi.RoleAdmin) && c.Role != string(fleetapi.RoleGroup) {
		return nil, forbidden{errors.New("a guest has no Claude token here")}
	}
	return c, nil
}

func tokenAdmin(r *http.Request) (*Caller, error) {
	c, err := tokenPerson(r)
	if err == nil && c.Role != string(fleetapi.RoleAdmin) {
		return nil, forbidden{errors.New("this is for an admin of the fleet")}
	}
	return c, err
}

// readClaudeToken reads a PUT's body. Its errors say nothing of what is in it.
func readClaudeToken(r *http.Request) (value, account string, poolTold bool, err error) {
	bad := &daemon.ClaudeTokenError{Status: http.StatusBadRequest, Code: "bad_token", Text: "the token cannot be read: want value and account, in at most 4 KiB"}
	b, rerr := io.ReadAll(io.LimitReader(r.Body, mostClaudeToken+1))
	defer clear(b)
	var in struct {
		Value    string `json:"value"`
		Account  string `json:"account"`
		PoolTold bool   `json:"pool_told"`
	}
	if rerr != nil || len(b) > mostClaudeToken || json.Unmarshal(b, &in) != nil {
		return "", "", false, bad
	}
	return in.Value, in.Account, in.PoolTold, nil
}

func claudeTokenRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	person := []scope{full, member}
	route("GET "+pathClaudeToken, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		c, err := tokenPerson(r)
		if err != nil {
			return nil, err
		}
		o, err := opsAs[ClaudeTokenOps](ops)
		if err != nil {
			return nil, err
		}
		return o.ClaudeTokenOf(c.Login, time.Now())
	}, person...)
	route("PUT "+pathClaudeToken, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		c, err := tokenPerson(r)
		if err != nil {
			return nil, err
		}
		o, err := opsAs[ClaudeTokenOps](ops)
		if err != nil {
			return nil, err
		}
		value, account, told, err := readClaudeToken(r)
		if err != nil {
			return nil, err
		}
		return o.PutClaudeToken(r.Context(), c.Login, value, account, told, time.Now())
	}, person...)
	route("GET "+pathClaudeTokens, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if _, err := tokenAdmin(r); err != nil {
			return nil, err
		}
		o, err := opsAs[ClaudeTokenOps](ops)
		if err != nil {
			return nil, err
		}
		return o.ClaudeTokenList(time.Now())
	}, full)
	route("DELETE "+pathClaudeTokens+"/{login}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		c, err := tokenAdmin(r)
		if err != nil {
			return nil, err
		}
		o, err := opsAs[ClaudeTokenOps](ops)
		if err != nil {
			return nil, err
		}
		if err := o.RemoveClaudeToken(r.Context(), r.PathValue("login"), c.Login); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	}, full)
	route("PUT "+pathClaudeTokens+"/{login}/agent", func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := tokenAdmin(r)
		if err != nil {
			return nil, err
		}
		o, err := opsAs[ClaudeTokenOps](ops)
		if err != nil {
			return nil, err
		}
		var in struct {
			Agent string `json:"agent"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, mostClaudeToken)).Decode(&in) != nil || in.Agent == "" {
			return nil, &daemon.ClaudeTokenError{Status: http.StatusBadRequest, Text: "want agent, an agent's name"}
		}
		if err := o.GiveClaudeToken(r.PathValue("login"), in.Agent, c.Login, time.Now()); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "agent": in.Agent}, nil
	}, full)
	route("DELETE "+pathClaudeTokens+"/{login}/agent", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		c, err := tokenAdmin(r)
		if err != nil {
			return nil, err
		}
		o, err := opsAs[ClaudeTokenOps](ops)
		if err != nil {
			return nil, err
		}
		agent, err := o.TakeClaudeToken(r.PathValue("login"), c.Login)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "agent": agent}, nil
	}, full)
}

// claudeTokenAsks adds to whoami what a person's client is to know of their token: nothing for anybody else.
func claudeTokenAsks(out map[string]any, r *http.Request, ops Ops) {
	c, err := tokenPerson(r)
	if err != nil {
		return
	}
	o, err := opsAs[ClaudeTokenOps](ops)
	if err != nil {
		return
	}
	state, pool := o.ClaudeTokenAsks(c.Login, time.Now())
	if state != "" {
		out["claude_token"] = state
	}
	if pool {
		out["claude_pool"] = true
	}
}
