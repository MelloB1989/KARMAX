package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// Build hosts come from fleet.yaml, read once, and from `fleetctl host add`, kept in the ledger: temporary ones, which
// leave at their time, when told to, or once they have not answered for hostDeadAfter. What runs on one that leaves
// goes back to the queue, once. Everything that asks for a build host asks here, so it sees both kinds.

const (
	hostDeadAfter = 5 * time.Minute  // a temporary host failing its probes this long is gone
	hostWindDown  = 2 * time.Minute  // how long the jobs of a host that leaves may take to stop
	hostGoneStop  = 30 * time.Second // and one of them to be killed and cleaned up there
	maxHostDrain  = 6 * time.Hour
	privateLabel  = "private" // sched's label of a host private code may go to, and of a job that has some
)

var errHostGone = errors.New("its build host is gone")

// errPrivateCode is a Ship of code or secrets that may not go to its host.
var errPrivateCode = errors.New("the build host is not marked private, and the job's code or secrets are")

// ErrHostBusy is a host that still runs jobs after its drain: it stays, without new ones.
var ErrHostBusy = fmt.Errorf("%w: jobs still run there", ErrConflict)

// tempHost is a build host added while fleetd runs.
type tempHost struct {
	config.BuildHost
	until, added time.Time
	draining     bool // takes no new job
}

// tempHosts are the temporary build hosts. A placement holds mu to read, so once draining is set none is under way.
type tempHosts struct {
	mu  sync.RWMutex
	m   map[string]tempHost
	add sync.Mutex // one AddHost at a time: each looks at the hosts there are
}

func (t *tempHosts) get(name string) (tempHost, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	h, ok := t.m[name]
	return h, ok
}

func (t *tempHosts) all() map[string]tempHost {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return maps.Clone(t.m)
}

// loadTempHosts reads the temporary hosts an earlier fleetd knew.
func (f *Fleet) loadTempHosts() error {
	rows, err := f.db.BuildHosts()
	if err != nil {
		return err
	}
	f.temps.m = map[string]tempHost{}
	for _, r := range rows {
		h, err := config.ParseTemporaryHost(r.Name, []byte(r.Spec))
		if err == nil {
			err = f.freeHostName(r.Name)
		}
		if err != nil { // fleet.yaml has the name now, or this fleetd reads specs more strictly
			if err := f.db.DropBuildHost(r.Name); err != nil {
				return err
			}
			continue
		}
		f.temps.m[r.Name] = tempHost{BuildHost: h, until: r.Until, added: r.Added, draining: r.Draining}
	}
	return nil
}

// freeHostName refuses a name fleet.yaml has.
func (f *Fleet) freeHostName(name string) error {
	_, build := f.cfg.BuildHosts[name]
	if _, agents := f.cfg.Hosts[name]; build || agents {
		return fmt.Errorf("%w: %s is one of fleet.yaml's hosts", ErrRefused, name)
	}
	return nil
}

// buildHostCfg is a build host of either kind; a draining one is disabled.
func (f *Fleet) buildHostCfg(name string) (config.BuildHost, bool) {
	if h, ok := f.cfg.BuildHosts[name]; ok {
		return h, true
	}
	h, ok := f.temps.get(name)
	h.Disabled = h.Disabled || h.draining
	return h.BuildHost, ok
}

// buildHostNames is every build host of either kind, sorted.
func (f *Fleet) buildHostNames() []string {
	names := f.cfg.BuildHostNames()
	for n := range f.temps.all() {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// schedConfig is what sched goes by for the whole fleet, whichever hosts there are.
func (f *Fleet) schedConfig() sched.Config {
	cp := f.cfg.Compute
	return sched.Config{MaxPerAgent: cp.PerAgent, StuckAfter: cp.AlertAfter, Image: cp.Image, Owner: f.fleetID}
}

// takesPrivate reports whether a build host may have a private repo's code: marked so, or fleet.yaml's and not marked.
func (f *Fleet) takesPrivate(name string) bool {
	h, ok := f.buildHostCfg(name)
	if h.Private != nil {
		return ok && *h.Private
	}
	_, static := f.cfg.BuildHosts[name]
	return static
}

// jobIsPublic reports whether a job's code may go to any host: its worktree is of a repo named in compute.public_repos.
// It asks git where the worktree really belongs, for a job's repo is what the agent says. Whatever is not known is private.
func (f *Fleet) jobIsPublic(ctx context.Context, agent, dir, repo string, secrets []string) bool {
	public := f.cfg.Compute.PublicRepos
	if len(public) == 0 || len(secrets) > 0 {
		return false
	}
	if agent == fleetdAgent { // fleetd made the tree and named its repo
		return repo != "" && slices.Contains(public, repo)
	}
	name, _ := f.worktreeOf(ctx, agent, dir)
	return name != "" && slices.Contains(public, name)
}

// AddHost adds a temporary build host, once it has answered.
func (f *Fleet) AddHost(ctx context.Context, r fleetapi.HostRequest, now time.Time) (*fleetapi.BuildHost, error) {
	if !f.cfg.Compute.On() {
		return nil, fmt.Errorf("%w: compute is off", ErrRefused)
	}
	h, err := config.ParseTemporaryHost(r.Name, r.Spec)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	if !r.Until.After(now) {
		return nil, fmt.Errorf("%w: until: want a time to come, as RFC 3339", ErrBadInput)
	}
	if err := f.freeHostName(r.Name); err != nil {
		return nil, err
	}
	f.temps.add.Lock()
	defer f.temps.add.Unlock()
	taken := fmt.Errorf("%w: %s: %v", ErrRefused, r.Name, ledger.ErrHostTaken)
	if _, ok := f.temps.get(r.Name); ok {
		return nil, taken
	}
	// A machine that left under this name may still have jobs winding down.
	if n, err := f.jobsOn(r.Name); err != nil {
		return nil, err
	} else if n > 0 {
		return nil, fmt.Errorf("%w: %s: %d jobs of the last host of this name have not ended yet", ErrRefused, r.Name, n)
	}
	if err := f.ownMachine(ctx, h); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrRefused, r.Name, err)
	}
	s := f.schedInit()
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if _, err := s.hosts.Containers(pctx, sched.Host{Name: r.Name, Exec: h.Exec}); err != nil {
		return nil, fmt.Errorf("%w: %s does not answer: %s", ErrRefused, r.Name, f.hostError(r.Name, err).text)
	}
	f.temps.mu.Lock()
	defer f.temps.mu.Unlock()
	err = f.db.AddBuildHost(ledger.BuildHost{Name: r.Name, Spec: string(r.Spec), Until: r.Until, Added: now})
	if errors.Is(err, ledger.ErrHostTaken) {
		return nil, taken
	}
	if err != nil {
		return nil, err
	}
	s.forgetHost(r.Name)
	s.mu.Lock()
	s.seen[r.Name] = now
	s.mu.Unlock()
	if f.temps.m == nil {
		f.temps.m = map[string]tempHost{}
	}
	f.temps.m[r.Name] = tempHost{BuildHost: h, until: r.Until, added: now}
	f.event("", "fleet.host.added", "", map[string]string{"host": r.Name, "until": r.Until.UTC().Format(time.RFC3339)})
	f.touch()
	return &fleetapi.BuildHost{Name: r.Name, Temporary: true, Until: &r.Until, Reachable: true, IdleSince: &now}, nil
}

// forgetHost drops what is known of a build host, so another machine of its name starts afresh.
func (s *schedState) forgetHost(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range []map[string]time.Time{s.seen, s.failing, s.away, s.swept} {
		delete(m, name)
	}
	for _, m := range []map[string]bool{s.down, s.stopped} {
		delete(m, name)
	}
	for _, m := range []map[string]hostNote{s.probe, s.sweep} {
		delete(m, name)
	}
}

// RemoveHost takes a temporary build host away: no new job from now, then up to drain for those that run. With no
// drain they are stopped and go back to the queue. ErrHostBusy when some still run; a host not there is gone already.
func (f *Fleet) RemoveHost(ctx context.Context, name string, drain time.Duration) error {
	if _, ok := f.temps.get(name); !ok {
		return f.freeHostName(name)
	}
	if drain < 0 || drain > maxHostDrain {
		return fmt.Errorf("%w: drain %s: want 0s to %s", ErrBadInput, drain, Dur(maxHostDrain))
	}
	f.schedInit()
	if err := f.drainHost(name); err != nil {
		return err
	}
	wait := drain
	if drain == 0 {
		wait = hostWindDown
	}
	end := time.Now().Add(wait)
	for {
		if _, ok := f.temps.get(name); !ok {
			return nil // it left meanwhile
		}
		if drain == 0 {
			f.stopJobsOn(name) // again each time: a job fleetd found after a restart gets its runner at a tick
		}
		n, err := f.jobsOn(name)
		if err != nil {
			return err
		}
		if n == 0 || drain == 0 && time.Now().After(end) {
			return f.dropHost(name, "it was taken away")
		}
		if time.Now().After(end) {
			return fmt.Errorf("%w (%d on %s): it stays, without new ones", ErrHostBusy, n, name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(f.hostPoll):
		}
	}
}

// drainHost keeps new jobs from a temporary host, for good.
func (f *Fleet) drainHost(name string) error {
	f.temps.mu.Lock()
	defer f.temps.mu.Unlock()
	h, ok := f.temps.m[name]
	if !ok || h.draining {
		return nil
	}
	if err := f.db.DrainBuildHost(name); err != nil {
		return err
	}
	h.draining = true
	f.temps.m[name] = h
	f.touch()
	return nil
}

// dropHost forgets a temporary host. A job still placed there is put back by its runner or, without one, by reapJobs.
func (f *Fleet) dropHost(name, why string) error {
	f.temps.mu.Lock()
	defer f.temps.mu.Unlock()
	if _, ok := f.temps.m[name]; !ok {
		return nil
	}
	if err := f.db.DropBuildHost(name); err != nil {
		return err
	}
	delete(f.temps.m, name)
	f.sched.forgetHost(name)
	f.Log("build host %s is gone: %s", name, why)
	f.event("", "fleet.host.removed", "", map[string]string{"host": name, "why": why})
	f.touch()
	return nil
}

// jobsOn counts the jobs placed on a build host.
func (f *Fleet) jobsOn(name string) (int, error) {
	js, err := f.db.Jobs(ledger.JobQuery{Host: name, States: placedJobStates, Limit: 1000})
	return len(js), err
}

// stopJobsOn tells the runners of a host's jobs that it leaves: each stops its job and puts it back in the queue.
func (f *Fleet) stopJobsOn(name string) {
	js, err := f.db.Jobs(ledger.JobQuery{Host: name, States: placedJobStates, Limit: 1000})
	if err != nil {
		f.Log("ledger: jobs on %s: %v", name, err)
		return
	}
	s := &f.sched
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range js {
		if cancel, live := s.live[j.ID]; live && !s.moving[j.ID] {
			s.moving[j.ID] = true
			cancel(errHostGone)
		}
	}
}

// tickTempHosts takes away the temporary hosts whose time has come, and those that stopped answering.
func (f *Fleet) tickTempHosts(now time.Time) {
	s := &f.sched
	for name, h := range f.temps.all() {
		s.mu.Lock()
		failing := s.failing[name]
		s.mu.Unlock()
		why, wait := "", true
		switch {
		case !failing.IsZero() && now.Sub(failing) >= hostDeadAfter:
			why, wait = "it has not answered for "+Dur(hostDeadAfter), false
		case !now.Before(h.until):
			why, wait = "its time is over", now.Before(h.until.Add(hostWindDown))
		default:
			continue
		}
		if err := f.drainHost(name); err != nil {
			f.Log("ledger: build host %s: %v", name, err)
			continue
		}
		f.stopJobsOn(name)
		if n, err := f.jobsOn(name); wait && (n > 0 || err != nil) {
			continue // its jobs are still stopping: the next tick looks again
		}
		if err := f.dropHost(name, why); err != nil {
			f.Log("ledger: build host %s: %v", name, err)
		}
	}
}

// rerunJob puts a job back in the queue because its host left; the second time in its life the job is lost instead.
// It reports whether the job waits again.
func (f *Fleet) rerunJob(j ledger.Job, now time.Time) bool {
	why := "its build host went away before its command began"
	if was, err := f.db.GetJob(j.ID); err != nil || was.State == ledger.JobRunning || was.Handed == nil || *was.Handed {
		why = "its build host went away: it had begun and runs again from the start"
	}
	ok, err := f.db.RerunJob(j.ID, j.Host, now)
	if err != nil {
		f.Log("ledger: job %s: %v", j.ID, err) // still placed on a host that leaves: reapJobs tries again
		return false
	}
	if ok {
		f.Log("job %s: build host %s is gone; it is queued again: %s", j.ID, j.Host, why)
		f.event(j.Agent, "fleet.job.requeued", "", map[string]string{"job": j.ID, "host": j.Host, "why": why})
		f.touch()
		return true
	}
	msg := "build host " + j.Host + " went away, as the one before it did"
	if f.endJobIf(j.ID, placedJobStates, ledger.JobLost, nil, msg, now) == nil {
		f.event(j.Agent, "fleet.job.lost", "", map[string]string{"job": j.ID, "host": j.Host})
	}
	return false
}

// moveBack says that a job's runner is about to put it back in the queue: from here on a cancel ends the job itself
// (CancelJob). It reports false when a cancel came first.
func (s *schedState) moveBack(ctx context.Context, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if context.Cause(ctx) == errJobCancelled {
		return false
	}
	s.moving[id] = true
	return true
}

// keepPrivate puts a job whose code turned out private back in the queue, for the hosts that may have it.
func (f *Fleet) keepPrivate(ctx context.Context, j ledger.Job) bool {
	if !f.sched.moveBack(ctx, j.ID) {
		return false
	}
	ok, err := f.db.KeepPrivate(j.ID, j.Host)
	if err != nil {
		f.Log("ledger: job %s: %v", j.ID, err)
	}
	if ok {
		f.Log("job %s: nothing went to %s: %v; it waits for a host that is", j.ID, j.Host, errPrivateCode)
		f.event(j.Agent, "fleet.job.requeued", "", map[string]string{"job": j.ID, "host": j.Host, "why": errPrivateCode.Error()})
		f.touch()
	}
	return ok
}

// hostLeft reports whether a job that failed on a temporary host failed because the machine went away: told so, or no
// longer answering. A machine being shut down kills its containers first (exit 137 or 143), so those are looked at for
// a while. The host then takes no job until it answers again.
func (f *Fleet) hostLeft(ctx context.Context, id string, h sched.Host, exit int) bool {
	s := &f.sched
	if context.Cause(ctx) == errHostGone {
		return s.moveBack(ctx, id)
	}
	if _, static := f.cfg.BuildHosts[h.Name]; static {
		return false
	}
	looks := 1
	if exit == 137 || exit == 143 {
		looks = 4
	}
	for i := range looks {
		if i > 0 {
			time.Sleep(f.hostLook)
		}
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeTimeout)
		_, err := s.hosts.Containers(c, h)
		cancel()
		if err != nil {
			if f.stopsNow() { // so it says nothing about the host
				return false
			}
			s.mu.Lock()
			s.down[h.Name] = true
			s.mu.Unlock()
			return s.moveBack(ctx, id)
		}
	}
	return false
}

// BuildHostList is every build host, for fleetctl host ls.
func (f *Fleet) BuildHostList(now time.Time) ([]fleetapi.BuildHost, error) {
	out := []fleetapi.BuildHost{}
	for _, name := range f.buildHostNames() {
		st := f.buildHostState(name, now)
		h := fleetapi.BuildHost{Name: name, Disabled: st.Disabled, Reachable: st.Reachable}
		idle := f.Started
		if t, ok := f.temps.get(name); ok {
			h.Temporary, h.Until, idle = true, &t.until, t.added
		}
		n, err := f.jobsOn(name)
		if err != nil {
			return nil, err
		}
		if h.Jobs = n; n == 0 {
			last, err := f.db.LastJobEnd(name)
			if err != nil {
				return nil, err
			}
			if last.After(idle) {
				idle = last
			}
			h.IdleSince = &idle
		}
		out = append(out, h)
	}
	return out, nil
}
