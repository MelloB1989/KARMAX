package daemon

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// In doubt an account is not held: a hold takes a healthy agent away, a dead
// login only sends a run on to the next one.
const (
	// refusedApart is how far apart the first and the last of the refusals in a
	// row must be before a login counts as dead.
	refusedApart = 2 * time.Minute
	// refusedStale is when a refusal is too old to be in a row with the next one.
	refusedStale = 30 * time.Minute
	// loginTryEvery is how often a held account's login is tried in its container.
	loginTryEvery = 5 * time.Minute
	// outageSpan is how close together logins begin to be refused when it is the provider's trouble.
	outageSpan = 10 * time.Minute
	// outageFor is how long logins refused together pass for the provider's trouble while others work.
	outageFor = 2 * time.Hour
	// outageAfter is how long after an outage nobody is held: the logins do not all come back at once.
	outageAfter = 5 * time.Minute
	// openQuestionFor is how long an unanswered question keeps a session without a task.
	openQuestionFor = time.Hour
)

// refusals are refusals in a row of one login: the quota probe's, or a container's.
type refusals struct{ first, last time.Time }

func (r refusals) live(now time.Time) bool {
	return !r.first.IsZero() && now.Sub(r.last) <= refusedStale
}

// loginWatch is what fleetd heard of an account's login lately. It is not
// kept over a restart: then the refusals are counted anew.
type loginWatch struct {
	probe, container refusals
	on               string    // the worker whose container's login was refused, or is in doubt
	doubt            time.Time // since when on's login is to be tried, for a refusal that does not count by itself
	good, proved     time.Time // when any login of it last worked, and when a container's did
	start            time.Time // when a task last could not start for the login, until it works
	unsure           time.Time // since when the tries of an account set aside get no answer
	tried            time.Time
	trying           bool
	saying           bool // sayAside has a notice on its way
}

// began is when the account's refusals began, or zero.
func (w *loginWatch) began(now time.Time) time.Time {
	var t time.Time
	for _, r := range []refusals{w.probe, w.container} {
		if r.live(now) && (t.IsZero() || r.first.Before(t)) {
			t = r.first
		}
	}
	return t
}

// outage is what fleetd knows of the provider's trouble with logins.
type outage struct {
	at      time.Time       // when it was last seen
	all     time.Time       // when no login worked at all, last
	toldAll bool            // you were told that all are refused
	told    map[string]bool // the accounts you were told of, refused while others worked
}

// login is an account's loginWatch. The caller holds f.mu.
func (f *Fleet) login(account string) *loginWatch {
	w := f.logins[account]
	if w == nil {
		w = &loginWatch{}
		f.logins[account] = w
	}
	return w
}

// noteRefusal counts the API's own refusal of a login: the quota probe's, or
// that of on's container. judgeLogins says what follows.
func (f *Fleet) noteRefusal(account, on string, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.login(account)
	r := &w.probe
	if on != "" {
		r, w.on = &w.container, on
	}
	if !r.live(now) || now.Before(r.first) {
		r.first = now
	}
	r.last = now
}

// probeUnclear is a probe that says nothing of the login: the refusals before it are not in a row with the next.
func (f *Fleet) probeUnclear(account string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.logins[account]; w != nil {
		w.probe = refusals{}
	}
}

// doubtLogin has the login of name's container tried soon: something there
// said that it was refused, but not in the API's own words.
func (f *Fleet) doubtLogin(name string, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if w := f.login(f.worker(name).Account); w.doubt.IsZero() {
		w.on, w.doubt = name, now
	}
}

// judgeLogins holds those of the accounts whose login is dead: refused in a
// row, refusedApart or more. When all logins are refused, or most of them began
// to be at about the same time, it may be the provider's trouble: nobody is
// held for it or shortly after it, and you are told once. It passes for that no
// longer than outageFor while other logins work.
func (f *Fleet) judgeLogins(ctx context.Context, accounts []string, now time.Time) {
	for _, account := range accounts {
		hold, on, drop, text := f.judgeLogin(account, now)
		for _, a := range drop {
			f.dropHold(a)
		}
		if text != "" {
			f.alert(context.WithoutCancel(ctx), f.cfg.Orchestrator.Name, text)
		}
		if hold.probe {
			f.signOut(ctx, account, "", now)
		}
		if hold.container {
			f.signOut(ctx, account, on, now)
		}
	}
}

// deadLogins says which logins of an account are dead.
type deadLogins struct{ probe, container bool }

// judgeLogin is judgeLogins for one account: what to hold it for, whose holds
// to drop, and what to tell you.
func (f *Fleet) judgeLogin(account string, now time.Time) (hold deadLogins, on string, drop []string, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.login(account)
	// A hold from before counts too: after a restart it is all that is known.
	began := func(a string) time.Time {
		b := f.login(a).began(now)
		if d := f.dead[a]; !b.IsZero() && !d.Since().IsZero() && !d.Began.IsZero() && d.Began.Before(b) {
			return d.Began
		}
		return b
	}
	mine := began(account)
	if mine.IsZero() {
		return
	}
	var refused, together []string
	heard := 0
	for a, x := range f.logins {
		if b := began(a); !b.IsZero() {
			heard++
			refused = append(refused, a)
			if b.Sub(mine).Abs() <= outageSpan {
				together = append(together, a)
			}
		} else if !x.good.IsZero() && now.Sub(x.good) <= refusedStale {
			heard++
		}
	}
	slices.Sort(together)
	all := len(refused) >= 2 && len(refused) == heard
	if all {
		f.outage.all = now
	}
	// overdue: refused for outageFor while others worked.
	overdue := func(a string) bool {
		since := began(a)
		if f.outage.all.After(since) {
			since = f.outage.all
		}
		return now.Sub(since) >= outageFor
	}
	// The container's own login says more than the probe's of what a task there meets.
	dead := deadLogins{
		probe:     w.probe.live(now) && w.probe.last.Sub(w.probe.first) >= refusedApart && !w.proved.After(w.probe.first),
		container: w.container.live(now) && w.container.last.Sub(w.container.first) >= refusedApart,
	}
	if !all && (overdue(account) || len(together) < 2 || 2*len(together) <= heard) {
		if overdue(account) || f.outage.at.IsZero() || now.Sub(f.outage.at) >= outageAfter {
			return dead, w.on, nil, ""
		}
		return
	}
	if f.outage.at.IsZero() || now.Sub(f.outage.at) > refusedStale {
		f.outage.toldAll, f.outage.told = false, map[string]bool{}
	}
	f.outage.at = now
	for _, a := range together { // not a hold from before the outage
		if s := f.dead[a].Since(); !s.IsZero() && now.Sub(s) <= 2*outageSpan && !overdue(a) {
			drop = append(drop, a)
		}
	}
	switch news := slices.ContainsFunc(together, func(a string) bool { return !f.outage.told[a] }); {
	case !dead.probe && !dead.container: // one refusal is no news
	case all && !f.outage.toldAll:
		f.outage.toldAll = true
		text = fmt.Sprintf("the provider refuses all logins (%d of %d accounts at about the same time): no agent is held back for it", len(refused), heard)
	case !all && news && (f.outage.all.IsZero() || now.Sub(f.outage.all) >= outageAfter):
		var each []string
		for _, a := range together {
			f.outage.told[a] = true
			name, who := f.accountAgents(a)
			each = append(each, fmt.Sprintf("%s: log its account in again, then fleetctl enable %s", who, name))
		}
		text = fmt.Sprintf("the logins of %d of %d accounts are refused since about the same time, while others work. It may be the provider's trouble, so they are not held back for it until it has lasted %s. If it does not pass: %s",
			len(together), heard, Dur(outageFor), strings.Join(each, "; "))
	}
	return deadLogins{}, "", drop, text
}

// checkLogins tries, beside the tick, the login of every account that is held
// or in doubt in its container, so that no hold outlives a login that works.
func (f *Fleet) checkLogins(now time.Time) {
	f.asidesOver(now)
	f.mu.Lock()
	var due, say, owed []string
	for account, d := range f.dead {
		if !d.Since().IsZero() {
			f.login(account)
		}
		if !d.Aside.IsZero() { // from before a restart too
			f.login(account)
		}
		if d.AsideBack || !d.Aside.IsZero() && !d.Told() {
			say = append(say, account)
		}
		if d.Owed && !d.Since().IsZero() {
			owed = append(owed, account)
		}
	}
	for account, w := range f.logins {
		held, aside := !f.dead[account].Since().IsZero(), !f.dead[account].Aside.IsZero()
		if !held && !w.doubt.IsZero() && now.Sub(w.doubt) > refusedStale {
			w.doubt = time.Time{} // nothing came of it
		}
		every := loginTryEvery
		if !held {
			every = refusedApart
		}
		if (held || aside || !w.doubt.IsZero() || w.container.live(now)) && !w.trying && (w.tried.IsZero() || now.Sub(w.tried).Abs() >= every) {
			w.trying, w.tried = true, now
			due = append(due, account)
		}
	}
	f.mu.Unlock()
	if len(owed) > 0 {
		f.goPass(&f.loginWG, func(ctx context.Context) {
			for _, account := range owed {
				f.saySignedOut(ctx, account, now)
			}
		})
	}
	if len(say) > 0 && f.cfg.Requests.Awake(now) {
		f.goPass(&f.loginWG, func(ctx context.Context) {
			for _, account := range say {
				f.sayAside(ctx, account, now)
			}
		})
	}
	for _, account := range due {
		done := func() { f.mu.Lock(); f.login(account).trying = false; f.mu.Unlock() }
		if !f.goPass(&f.loginWG, func(ctx context.Context) { defer done(); f.tryLogin(ctx, account, now) }) {
			done()
		}
	}
}

// tryLogin asks the API with the login of the account's containers, the one in
// doubt first; the next one only when there is no answer from that.
func (f *Fleet) tryLogin(ctx context.Context, account string, now time.Time) {
	f.mu.Lock()
	first := cmp.Or(f.dead[account].On, f.login(account).on)
	f.mu.Unlock()
	names := []string{}
	if f.worker(first).Account == account && first != "" {
		names = append(names, first)
	}
	for _, w := range f.cfg.Workers() {
		if w.Account == account && !slices.ContainsFunc(names, func(n string) bool { return f.worker(n).Agent == w.Agent }) {
			names = append(names, w.Name)
		}
	}
	for i, name := range names {
		err := askLogin(ctx, f.box(name))
		switch {
		case err == nil && (i == 0 || first == ""):
			f.loginWorked(ctx, name, now)
		case err == nil:
			f.liftLogin(account) // the refused one cannot be asked, and this one works
		case errors.Is(err, quotaprobe.ErrDenied):
			f.mu.Lock()
			f.login(account).unsure = time.Time{}
			f.mu.Unlock()
			f.noteRefusal(account, name, now)
			f.judgeLogins(ctx, []string{account}, now)
		default:
			continue
		}
		return
	}
	f.mu.Lock()
	if w := f.login(account); w.unsure.IsZero() && !f.dead[account].Aside.IsZero() {
		w.unsure = now
	}
	f.mu.Unlock()
	f.asideUnsure(ctx, account, now)
}

// asideUnsure ends setAside for an account whose tries get no answer, for that proves nothing (an expired login that
// Claude Code would renew, no network): at once when any login of the account has worked since, else after refusedStale.
// While the container's own answer is no, a quota probe that works does not end it: its login may be another.
func (f *Fleet) asideUnsure(ctx context.Context, account string, now time.Time) {
	f.mu.Lock()
	w, aside := f.login(account), f.dead[account].Aside
	unsure := !aside.IsZero() && !w.unsure.IsZero()
	worked, over := unsure && w.good.After(aside), unsure && now.Sub(w.unsure) >= refusedStale
	if worked || over {
		w.unsure, w.start = time.Time{}, time.Time{}
	}
	f.mu.Unlock()
	switch {
	case worked:
		f.loginBack(ctx, account, func(d *reconcile.DeadLogin) { d.Aside, d.AsideTold = time.Time{}, false }, now)
	case over:
		f.dropAside(account)
		first, _ := f.accountAgents(account)
		f.event(first, "fleet.set_aside_over", "", map[string]string{"account": account, "why": "its login could not be tried"})
	}
}

// askScript sends the request $1 to $2 with the container's own login, which
// curl reads from its stdin: it is in no argument and nowhere in the output.
// A login of the file that has expired says nothing: Claude Code renews it. No login at all (noLogin) is an answer.
const askScript = `t=$CLAUDE_CODE_OAUTH_TOKEN f=${CLAUDE_CONFIG_DIR:-$HOME/.claude}/.credentials.json
if [ -z "$t" ]; then
  [ -e "$f" ] || exit 3
  t=$(jq -r '.claudeAiOauth | if (.accessToken // "") == "" then "none" elif .expiresAt > now * 1000 then .accessToken else "" end' "$f" 2>/dev/null)
  [ "$t" != none ] || exit 3
  [ -n "$t" ] || exit 4
fi
printf 'header = "Authorization: Bearer %s"\n' "$t" | curl -q -sS -m 20 -K - -H 'anthropic-beta: oauth-2025-04-20' -H 'anthropic-version: 2023-06-01' \
  -H 'content-type: application/json' --data "$1" -w '\n%{http_code}' "$2"`

// noLogin is askScript's exit code in a container that has no login.
const noLogin = 3

// askLogin is quotaprobe.Verdict of the login in a container.
func askLogin(ctx context.Context, b Box) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	res, err := b.Rsh(ctx, []string{"sh", "-c", askScript, "sh", quotaprobe.Body(), quotaprobe.URL}, nil, &out)
	if err != nil {
		return err
	}
	if res.Exit == noLogin && out.Len() == 0 {
		return fmt.Errorf("%w: the container has no login", quotaprobe.ErrDenied)
	}
	at := bytes.LastIndexByte(out.Bytes(), '\n')
	if res.Exit != 0 || at < 0 {
		return fmt.Errorf("no answer (exit %d)", res.Exit)
	}
	status, err := strconv.Atoi(strings.TrimSpace(out.String()[at:]))
	if err != nil {
		return err
	}
	return quotaprobe.Verdict(status, out.Bytes()[:at])
}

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
		told := d.Told()
		if d.Since().IsZero() {
			d.Began = cmp.Or(f.login(account).began(now), now)
		}
		switch {
		case on == "" && d.Probe.IsZero():
			d.Probe, d.ProbeTold = now, true
		case on != "" && d.Session.IsZero():
			d.Session, d.SessionTold, d.Refused, d.On, d.Print = now, true, now, on, ""
		}
		d.Owed = d.Owed || !told && d.Told()
	})
	if is == was {
		return
	}
	ctx = context.WithoutCancel(ctx) // a relay's may be over: you are told all the same
	name, _ := f.accountAgents(account)
	if was.Since().IsZero() {
		f.event(name, "fleet.signed_out", "", map[string]string{"account": account, "on": on})
	}
	if is.Owed {
		f.saySignedOut(ctx, account, now)
	}
}

// saySignedOut tells you, at any hour, that an account is signed out. What does not go out is kept while the account is
// held, and checkLogins comes again.
func (f *Fleet) saySignedOut(ctx context.Context, account string, now time.Time) {
	done, ok := f.beginSaying(account)
	if !ok {
		return
	}
	defer done()
	d := f.deadLogin(account)
	if !d.Owed || d.Since().IsZero() {
		return
	}
	name, who := f.accountAgents(account)
	out := f.alertOut(ctx, name, fmt.Sprintf("signed-out:%s:%d", account, d.Since().Unix()), now, who+" is signed out: its Claude login no longer works and needs you. New tasks go to other agents until it works again")
	f.editLogin(account, func(d *reconcile.DeadLogin) {
		if out {
			d.Owed = false
		} else if d.Since().IsZero() {
			d.AsideBack = false // back meanwhile, and you never heard of it
		}
	})
}

// beginSaying lets one notice at a time go out about an account's login; false while another is on its way.
func (f *Fleet) beginSaying(account string) (done func(), ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := f.login(account)
	if w.saying {
		return nil, false
	}
	w.saying = true
	return func() { f.mu.Lock(); f.login(account).saying = false; f.mu.Unlock() }, true
}

// setAside passes name's account over for new tasks from the first task on that could not start there for its login: a
// login that is refused then is tried at once and counts as dead only later (judgeLogin), and until then the agent would
// be picked first again. A try, a turn or a relay that gets through there ends it, and so do enable and a new login. When
// the logins of all accounts that could take a task are refused, it is the provider's trouble: nobody is set aside.
func (f *Fleet) setAside(ctx context.Context, name string, now time.Time) {
	account := f.worker(name).Account
	f.mu.Lock()
	w := f.login(account)
	w.start, w.tried, w.unsure = now, time.Time{}, time.Time{} // tried on the next tick
	if w.on == "" {
		w.on = name
	}
	f.mu.Unlock()
	if f.asidesOver(now) {
		return
	}
	was, is := f.editLogin(account, func(d *reconcile.DeadLogin) {
		if d.Aside.IsZero() {
			d.Aside = now
		}
		if d.On == "" {
			d.On = name
		}
	})
	if !was.Aside.IsZero() || is.Aside.IsZero() {
		return
	}
	first, _ := f.accountAgents(account)
	f.event(first, "fleet.set_aside", "", map[string]string{"account": account, "on": name})
	f.sayAside(context.WithoutCancel(ctx), account, now)
}

// sayAside tells you once that an account is set aside, or that one you were told of is back. What does not go out is kept,
// and checkLogins comes again; so it does after the quiet hours, in which nothing is said: what is over by the morning
// needs no word.
func (f *Fleet) sayAside(ctx context.Context, account string, now time.Time) {
	if !f.cfg.Requests.Awake(now) {
		return
	}
	done, ok := f.beginSaying(account)
	if !ok {
		return
	}
	defer done()
	var aside, back bool
	var since time.Time
	f.editLogin(account, func(d *reconcile.DeadLogin) {
		if d.AsideBack && (d.Told() || !d.Aside.IsZero()) { // you still take it for set aside, and it is
			d.AsideTold, d.AsideBack = d.AsideTold || !d.Aside.IsZero(), false
		}
		aside, back, since = !d.Aside.IsZero() && !d.Told(), d.AsideBack, d.Aside
	})
	first, who := f.accountAgents(account)
	switch {
	case back:
		if f.alertOut(ctx, first, "back:"+account, now, who+"'s Claude login works again: it takes tasks") {
			f.editLogin(account, func(d *reconcile.DeadLogin) { d.AsideBack = false })
		}
	case aside:
		out := f.alertOut(ctx, first, fmt.Sprintf("aside:%s:%d", account, since.Unix()), now, who+" is set aside: a task could not start there because its Claude login was refused. fleetd tries the login again and again, and new tasks go to other agents until it works. If it does not come back: log its account in again")
		f.editLogin(account, func(d *reconcile.DeadLogin) {
			if !out {
				d.AsideBack = false // back meanwhile, and you never heard of it
			} else if !d.AsideBack {
				d.AsideTold = true
			}
		})
	}
}

// asidesOver ends it for every account when the logins of all that could take a task are refused, and says whether so.
func (f *Fleet) asidesOver(now time.Time) bool {
	usable := map[string]bool{}
	for _, w := range f.cfg.Workers() {
		st := f.State(w.Name)
		if st.SignedOut.IsZero() && st.UnreachableSince.IsZero() && st.Phase != reconcile.Disabled && st.Phase != reconcile.Down && !w.Sandbox {
			usable[w.Account] = true
		}
	}
	f.mu.Lock()
	all := len(usable) > 1
	for a := range usable {
		w := f.logins[a]
		all = all && w != nil && (!w.began(now).IsZero() || !w.start.IsZero() && now.Sub(w.start) <= refusedStale)
	}
	f.mu.Unlock()
	if all {
		for a := range usable {
			f.dropAside(a)
		}
	}
	return all
}

func (f *Fleet) dropAside(account string) {
	f.editLogin(account, func(d *reconcile.DeadLogin) { d.Aside = time.Time{} })
}

// probeWorked is a quota probe that read the account: the probe's login works.
func (f *Fleet) probeWorked(ctx context.Context, account string, now time.Time) {
	f.mu.Lock()
	w := f.login(account)
	w.probe, w.good = refusals{}, now
	f.mu.Unlock()
	f.loginBack(ctx, account, func(d *reconcile.DeadLogin) { d.Probe, d.ProbeTold = time.Time{}, false }, now)
	f.asideUnsure(ctx, account, now)
}

// loginWorked is a turn, a relay or a try that got through in name's
// container: whatever the probe says, a task there can be done.
func (f *Fleet) loginWorked(ctx context.Context, name string, now time.Time) {
	w := f.worker(name)
	mine := func(on string) bool { return on == "" || f.worker(on).Agent == w.Agent }
	f.mu.Lock()
	x := f.login(w.Account)
	x.good = now
	if mine(x.on) {
		x.container, x.on, x.doubt, x.start, x.unsure, x.proved = refusals{}, "", time.Time{}, time.Time{}, time.Time{}, now
	}
	f.mu.Unlock()
	f.loginBack(ctx, w.Account, func(d *reconcile.DeadLogin) {
		if mine(d.On) {
			*d = reconcile.DeadLogin{AsideBack: d.AsideBack, Gone: d.Gone}
		}
	}, now)
	f.asideUnsure(ctx, w.Account, now)
}

// loginBack ends a hold by proof, and tells you when nothing of what you were
// told is left. The workers it disabled go on with their next tick (tickLogin).
func (f *Fleet) loginBack(ctx context.Context, account string, edit func(*reconcile.DeadLogin), now time.Time) {
	f.mu.Lock()
	saying := f.login(account).saying
	f.mu.Unlock()
	was, is := f.editLogin(account, edit)
	if is == was {
		return
	}
	ctx = context.WithoutCancel(ctx)
	name, who := f.accountAgents(account)
	if !was.Since().IsZero() && is.Since().IsZero() {
		f.event(name, "fleet.signed_in", "", map[string]string{"account": account})
	}
	if was.Owed && !is.Told() { // you have not heard that it was signed out, or are hearing it now
		f.editLogin(account, func(d *reconcile.DeadLogin) { d.Owed, d.AsideBack = false, d.AsideBack || saying })
	} else if (was.AsideTold || saying && !was.Aside.IsZero() && is.Aside.IsZero()) && !was.ProbeTold && !was.SessionTold && !is.Told() {
		f.editLogin(account, func(d *reconcile.DeadLogin) { d.AsideTold, d.AsideBack = false, true })
		f.sayAside(ctx, account, now)
	} else if was.Told() && !is.Told() {
		f.alert(ctx, name, who+"'s Claude login works again: it takes tasks")
	}
}

// liftLogin ends an account's hold without proof (enable, a new login in the
// container): should the login be refused again, you are not told again.
func (f *Fleet) liftLogin(account string) {
	f.mu.Lock()
	if w := f.logins[account]; w != nil { // the refusals until now do not count any more
		w.probe, w.container, w.on, w.doubt, w.start, w.unsure = refusals{}, refusals{}, "", time.Time{}, time.Time{}, time.Time{}
	}
	f.mu.Unlock()
	f.dropHold(account)
	f.dropAside(account)
}

// dropHold ends an account's hold; its refusals still count.
func (f *Fleet) dropHold(account string) {
	f.editLogin(account, func(d *reconcile.DeadLogin) { d.Probe, d.Session, d.Print = time.Time{}, time.Time{}, "" })
}

// lastRefused is when a login of the account was last refused, or zero.
func (f *Fleet) lastRefused(account string) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.dead[account].Refused
	if w := f.logins[account]; w != nil {
		for _, x := range []time.Time{w.probe.last, w.container.last, w.doubt} {
			if x.After(t) {
				t = x
			}
		}
	}
	return t
}

// tickLogin looks, on a worker's tick, whether its dead login works again: a
// turn of a session ended well since, or the container has another login. It
// returns the worker's state, let go when it was disabled for the login alone.
// The caller holds the worker's lock.
func (f *Fleet) tickLogin(ctx context.Context, name string, b Box, o reconcile.Obs, now time.Time) reconcile.State {
	account := f.worker(name).Account
	for _, e := range o.Events {
		own := f.State(name).SessionID
		mine := own == "" || e.Session == "" || e.Session == own // a claude in a tool call has no login of its own
		switch {
		case !mine:
		case e.Event == "Stop" && e.T > f.lastRefused(account).Unix():
			f.loginWorked(ctx, name, now)
		case e.Event == "StopFailure" && e.ErrorType() == reconcile.ReasonAuth:
			f.doubtLogin(name, now)
		}
	}
	if d := f.deadLogin(account); d.On == name && (!d.Session.IsZero() || !d.Aside.IsZero()) && o.ContainerUp && o.Unreachable == "" {
		if p := loginPrint(ctx, b); p != "" && p != d.Print {
			if d.Print != "" {
				f.event(name, "fleet.login_changed", "", map[string]string{"account": account})
				f.liftLogin(account)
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

// apiRefusal is the API's own JSON error in what a relay said.
var apiRefusal = regexp.MustCompile(`"type"\s*:\s*"(authentication|permission)_error"`)

// relayLogin learns from a relay to a worker whether its container's login works.
func (f *Fleet) relayLogin(ctx context.Context, to string, err error, now time.Time) {
	w, ok := f.cfg.Worker(to)
	switch {
	case !ok:
	case err == nil:
		f.loginWorked(ctx, to, now)
	case errors.Is(err, agent.ErrSignedOut) && apiRefusal.MatchString(err.Error()):
		f.noteRefusal(w.Account, to, now)
		f.judgeLogins(ctx, []string{w.Account}, now)
	case errors.Is(err, agent.ErrSignedOut):
		f.doubtLogin(to, now)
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
