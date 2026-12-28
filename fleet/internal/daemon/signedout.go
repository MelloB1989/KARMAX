package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// deniedProbes is how many quota probes in a row must refuse an account's
// login before it counts as dead: one may be the API's own trouble.
const deniedProbes = 2

// signedOutSince is since when an account's login does not work, or zero.
func (f *Fleet) signedOutSince(account string) time.Time {
	return f.deadLogin(account).Since()
}

func (f *Fleet) deadLogin(account string) reconcile.DeadLogin {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dead[account]
}

// editLogin changes what is known of an account's login, for its workers too,
// and returns it as it was and as it is.
func (f *Fleet) editLogin(account string, edit func(*reconcile.DeadLogin)) (was, is reconcile.DeadLogin) {
	var changed []reconcile.State
	f.mu.Lock()
	was = f.dead[account]
	is = was
	edit(&is)
	if is != was {
		f.dead[account] = is
		for n, st := range f.states {
			if f.worker(n).Account == account {
				st.SignedOut, st.DeadLogin = is.Since(), is
				f.states[n] = st
				changed = append(changed, st)
			}
		}
	}
	f.mu.Unlock()
	for _, st := range changed { // now, not on the tick: a restart must neither forget it nor bring it back
		f.logErr("save state of "+st.Name, f.db.SaveState(st))
	}
	return was, is
}

// signOut holds an account whose Claude login no longer works: its workers get
// no new tasks. on is the worker whose container's login was refused, "" when
// it was the quota probe's. The two may be different tokens, so each ends only
// by its own proof: probeWorked, loginWorked. You are told once until then.
func (f *Fleet) signOut(ctx context.Context, account, on string, now time.Time) {
	was, is := f.editLogin(account, func(d *reconcile.DeadLogin) {
		switch {
		case on == "" && d.Probe.IsZero():
			d.Probe, d.ProbeTold = now, true
		case on != "" && d.Session.IsZero():
			d.Session, d.SessionTold, d.Refused, d.On, d.Print = now, true, now, on, ""
		}
	})
	if is == was {
		return
	}
	ctx = context.WithoutCancel(ctx) // a relay's may be over: you are told all the same
	name, who := f.accountAgents(account)
	if was.Since().IsZero() {
		f.event(name, "fleet.signed_out", "", map[string]string{"account": account, "on": on})
	}
	if !was.Told() {
		f.alert(ctx, name, who+" is signed out: its Claude login no longer works and needs you. New tasks go to other agents until it works again")
	}
}

// probeWorked is a quota probe that read the account: the probe's login works.
func (f *Fleet) probeWorked(ctx context.Context, account string) {
	f.loginBack(ctx, account, func(d *reconcile.DeadLogin) { d.Probe, d.ProbeTold = time.Time{}, false })
}

// loginWorked is a turn or a relay that got through in name's container.
func (f *Fleet) loginWorked(ctx context.Context, name string) {
	w := f.worker(name)
	f.loginBack(ctx, w.Account, func(d *reconcile.DeadLogin) {
		if d.On != "" && f.worker(d.On).Agent == w.Agent {
			*d = reconcile.DeadLogin{Probe: d.Probe, ProbeTold: d.ProbeTold}
		}
	})
}

// loginBack ends a hold by proof, and tells you when nothing of what you were
// told is left. The workers it disabled go on with their next tick (tickLogin).
func (f *Fleet) loginBack(ctx context.Context, account string, edit func(*reconcile.DeadLogin)) {
	was, is := f.editLogin(account, edit)
	if is == was {
		return
	}
	ctx = context.WithoutCancel(ctx)
	name, who := f.accountAgents(account)
	if !was.Since().IsZero() && is.Since().IsZero() {
		f.event(name, "fleet.signed_in", "", map[string]string{"account": account})
	}
	if was.Told() && !is.Told() {
		f.alert(ctx, name, who+"'s Claude login works again: it takes tasks")
	}
}

// liftLogin ends an account's hold without proof (enable, a new login in the
// container): should the login be refused again, you are not told again.
func (f *Fleet) liftLogin(account string) {
	f.editLogin(account, func(d *reconcile.DeadLogin) { d.Probe, d.Session, d.Print = time.Time{}, time.Time{}, "" })
}

// tickLogin looks, on a worker's tick, whether its dead login works again: a
// turn of a session ended well since, or the container has another login. It
// returns the worker's state, let go when it was disabled for the login alone.
// The caller holds the worker's lock.
func (f *Fleet) tickLogin(ctx context.Context, name string, b Box, o reconcile.Obs) reconcile.State {
	account := f.worker(name).Account
	d := f.deadLogin(account)
	for _, e := range o.Events {
		if d.On != "" && e.Event == "Stop" && e.T > d.Refused.Unix() {
			f.loginWorked(ctx, name)
			break
		}
	}
	if d = f.deadLogin(account); d.On == name && !d.Session.IsZero() && o.ContainerUp && o.Unreachable == "" {
		if p := loginPrint(ctx, b); p != "" && p != d.Print {
			if d.Print != "" {
				f.event(name, "fleet.login_changed", "", map[string]string{"account": account})
				f.editLogin(account, func(d *reconcile.DeadLogin) { d.Session, d.Print = time.Time{}, "" })
			} else {
				f.editLogin(account, func(d *reconcile.DeadLogin) { d.Print = p })
			}
		}
	}
	st := f.State(name)
	if st.Phase == reconcile.Disabled && st.DisabledReason == reconcile.ReasonAuth && st.SignedOut.IsZero() {
		st.Phase, st.DisabledReason = reconcile.Standby, ""
		st.Alerted = maps.Clone(st.Alerted)
		delete(st.Alerted, "disabled")
	}
	return st
}

// loginScript prints a hash of what the container logs in with, never the login.
const loginScript = `{ printf %s "$CLAUDE_CODE_OAUTH_TOKEN"; cat "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/.credentials.json" 2>/dev/null; } | sha256sum`

// loginPrint tells one login of a container from another; "" when it cannot be read.
func loginPrint(ctx context.Context, b Box) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out bytes.Buffer
	res, err := b.Rsh(ctx, []string{"sh", "-c", loginScript}, nil, &out)
	if err != nil || res.Exit != 0 {
		return ""
	}
	p, _, _ := strings.Cut(out.String(), " ")
	return p
}

// relayLogin learns from a relay to a worker whether its container's login works.
func (f *Fleet) relayLogin(ctx context.Context, to string, err error, now time.Time) {
	w, ok := f.cfg.Worker(to)
	switch {
	case !ok:
	case err == nil:
		f.loginWorked(ctx, to)
	case errors.Is(err, agent.ErrSignedOut):
		f.signOut(ctx, w.Account, to, now)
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

// briefElsewhere gives a task whose agent's dead login refused the brief to
// another agent, with its files. in is its run, which named no agent; the task
// has been passed over by t.Agent. It happens once: the next refusal ends it.
func (f *Fleet) briefElsewhere(ctx context.Context, in RunRequest, t *ledger.Task, from, repo, brief string, now time.Time) error {
	in.Task, in.Queue = t.ID, min(in.Queue, time.Minute) // the giver is waiting for the answer
	rep, err := f.Run(ctx, in, now)
	f.attached.Delete(t.ID) // Run kept it for a first refusal
	if err != nil {
		f.passedOut(t.Agent, t.ID, t.Assigner, now)
		return err
	}
	if err := f.moveInbox(ctx, t.ID, t.Agent, rep.Agent); err != nil {
		f.closeUndelivered(rep.Agent, t.ID, t.Assigner, now)
		return err
	}
	_, err = f.deliver(ctx, RunRequest{Brief: brief, Repo: repo, From: from, Attach: true}, rep, t.Assigner, now)
	return err
}

// moveInbox copies a task's files from one agent's inbox to another's.
func (f *Fleet) moveInbox(ctx context.Context, task, from, to string) error {
	dir := strings.TrimSuffix(Inbox(task), "/")
	pr, pw := io.Pipe()
	got := make(chan error, 1)
	go func() {
		err := f.GetFiles(ctx, from, dir, pw)
		pw.CloseWithError(err)
		got <- err
	}()
	_, err := f.PutFiles(ctx, to, strings.TrimSuffix(dir, "/"+task), pr)
	pr.Close()
	if gerr := <-got; gerr != nil && !errors.Is(gerr, io.ErrClosedPipe) {
		return gerr
	}
	return err
}
