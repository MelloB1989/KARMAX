package daemon

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// deniedProbes is how many quota probes in a row must refuse an account's
// login before it counts as dead: one may be the API's own trouble.
const deniedProbes = 2

// signedOutSince is since when an account's login does not work, or zero.
func (f *Fleet) signedOutSince(account string) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.signedOut[account]
}

// setSignedOut records it for the account and its workers, whose next tick
// saves it. The caller holds f.mu.
func (f *Fleet) setSignedOut(account string, since time.Time) {
	if since.IsZero() {
		delete(f.signedOut, account)
	} else {
		f.signedOut[account] = since
	}
	for n, st := range f.states {
		if f.worker(n).Account == account {
			st.SignedOut = since
			f.states[n] = st
		}
	}
}

// signOut holds an account whose Claude login no longer works: its workers
// get no new tasks until a quota probe reads it again (signIn) or you enable
// one of them. You are told once.
func (f *Fleet) signOut(ctx context.Context, account string, now time.Time) {
	f.mu.Lock()
	if !f.signedOut[account].IsZero() {
		f.mu.Unlock()
		return
	}
	f.setSignedOut(account, now)
	f.mu.Unlock()
	name, who := f.accountAgents(account)
	ctx = context.WithoutCancel(ctx) // a relay's may be over: you are told all the same
	f.event(name, "fleet.signed_out", "", map[string]string{"account": account})
	f.alert(ctx, name, who+" is signed out: its Claude login no longer works and needs you. New tasks go to other agents until it works again")
}

// signIn ends the hold, on the first probe that reads the account.
func (f *Fleet) signIn(ctx context.Context, account string) {
	f.mu.Lock()
	was := f.signedOut[account]
	if !was.IsZero() {
		f.setSignedOut(account, time.Time{})
	}
	f.mu.Unlock()
	for _, n := range f.cfg.WorkerNames() {
		if st := f.State(n); f.worker(n).Account == account && st.Phase == reconcile.Disabled && st.DisabledReason == reconcile.ReasonAuth {
			f.enable(n)
		}
	}
	if was.IsZero() {
		return
	}
	name, who := f.accountAgents(account)
	ctx = context.WithoutCancel(ctx)
	f.event(name, "fleet.signed_in", "", map[string]string{"account": account})
	f.alert(ctx, name, who+"'s Claude login works again: it takes tasks")
}

// relaySignedOut holds the receiver's account when err says its login was refused.
func (f *Fleet) relaySignedOut(ctx context.Context, to string, err error, now time.Time) {
	if w, ok := f.cfg.Worker(to); ok && errors.Is(err, agent.ErrSignedOut) {
		f.signOut(ctx, w.Account, now)
	}
}

// accountAgents is the agent an account's events are filed under, and its
// agents for people; the account itself when it has none (the orchestrator's).
func (f *Fleet) accountAgents(account string) (first, all string) {
	var names []string
	for _, n := range f.cfg.AgentNames() {
		if f.cfg.Agents[n].Account == account {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return account, account
	}
	return names[0], strings.Join(names, ", ")
}
