package daemon

import (
	"context"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
	"github.com/MelloB1989/karmax/fleet/internal/mirror"
)

// syncTimeout bounds one repo's sync with one host.
const syncTimeout = 2 * time.Minute

// linkState is the hosts fleetd reaches over its own ssh (hostlink) and
// their code mirrors (mirror); empty when no host has link: ssh.
type linkState struct {
	set     *hostlink.Set
	syncers map[string]*mirror.Syncer
	busy    atomic.Bool
	mu      sync.Mutex
	last    time.Time
	seen    map[string]map[string]bool // host → repos its tasks named
	synced  map[string]time.Time
	syncErr map[string]string
}

// StartLinks starts the ssh link to every host with link: ssh.
func (f *Fleet) StartLinks(ctx context.Context) {
	l := &f.links
	l.set = hostlink.NewSet(f.cfg, func(s hostlink.Status) {
		kind := "fleet.host.link.down"
		if s.Up {
			kind = "fleet.host.link.up"
		}
		d := map[string]any{"host": s.Host, "restarts": s.Restarts}
		if !s.Up {
			d["err"] = s.Err
			f.Log("link to %s is down: %s", s.Host, s.Err)
		}
		f.event(s.Host, kind, "", d)
	})
	l.syncers = map[string]*mirror.Syncer{}
	l.seen, l.synced, l.syncErr = map[string]map[string]bool{}, map[string]time.Time{}, map[string]string{}
	for _, h := range f.cfg.MirrorHosts() {
		if sp, ok := hostlink.SpecFor(f.cfg, h); ok {
			l.syncers[h] = &mirror.Syncer{Host: h, Code: f.cfg.Code, RemoteCode: f.cfg.Code, Remote: sp}
		}
	}
	l.set.Start(ctx)
}

// mirrorOf is the syncer of a worker's host, if it keeps mirrors.
func (f *Fleet) mirrorOf(worker string) *mirror.Syncer {
	w, ok := f.cfg.Worker(worker)
	if !ok || f.links.syncers == nil {
		return nil
	}
	return f.links.syncers[w.Host]
}

func syncable(repo string) bool {
	return repo != "" && !strings.ContainsAny(repo, `/\`) && repo != "." && repo != ".." && repo != ".mirror"
}

// syncOut brings the worker's host's mirror of repo up to canonical before it
// is handed a brief; a failure is logged and the brief still goes.
func (f *Fleet) syncOut(ctx context.Context, worker, repo string) {
	s := f.mirrorOf(worker)
	if s == nil || !syncable(repo) {
		return
	}
	f.links.mu.Lock()
	if f.links.seen[s.Host] == nil {
		f.links.seen[s.Host] = map[string]bool{}
	}
	f.links.seen[s.Host][repo] = true
	f.links.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	res, err := s.Out(ctx, repo)
	f.synced(s.Host, repo, "out", res, err)
}

// syncBack takes a worker's host's agent branches into canonical before its
// report or done reaches anyone.
func (f *Fleet) syncBack(ctx context.Context, worker, task string) {
	s := f.mirrorOf(worker)
	if s == nil {
		return
	}
	repos := f.repos(s.Host)
	if t, err := f.db.Task(task); task != "" && err == nil && syncable(t.Repo) && !contains(repos, t.Repo) {
		repos = append(repos, t.Repo)
	}
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	for _, r := range repos {
		res, err := s.Back(ctx, r)
		f.synced(s.Host, r, "back", res, err)
	}
}

// repos are the repos kept in sync with a host: sync.repos, else those its tasks named.
func (f *Fleet) repos(host string) []string {
	if len(f.cfg.Sync.Repos) > 0 {
		return append([]string(nil), f.cfg.Sync.Repos...)
	}
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	var out []string
	for r := range f.links.seen[host] {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func (f *Fleet) synced(host, repo, way string, res mirror.Result, err error) {
	for _, sk := range res.Skipped {
		f.Log("sync %s %s %s: left %s alone: %s", way, host, repo, sk.Ref, sk.Why)
	}
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	if err != nil {
		f.Log("sync %s %s %s: %v", way, host, repo, err)
		f.links.syncErr[host] = repo + ": " + err.Error()
		return
	}
	f.links.synced[host] = time.Now()
	delete(f.links.syncErr, host)
}

// tickLinks syncs every mirror both ways every sync.every, in the background.
func (f *Fleet) tickLinks(ctx context.Context, now time.Time) {
	l := &f.links
	if len(l.syncers) == 0 || now.Sub(l.last) < f.cfg.Sync.Every || !l.busy.CompareAndSwap(false, true) {
		return
	}
	l.last = now
	go func() {
		defer l.busy.Store(false)
		var wg sync.WaitGroup
		for h, s := range l.syncers {
			if st, _ := l.set.Status(h); !st.Up {
				continue
			}
			wg.Add(1)
			go func(h string, s *mirror.Syncer) {
				defer wg.Done()
				for _, r := range f.repos(h) {
					sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncTimeout)
					res, err := s.Out(sctx, r)
					f.synced(h, r, "out", res, err)
					if err == nil {
						res, err = s.Back(sctx, r)
						f.synced(h, r, "back", res, err)
					}
					cancel()
				}
			}(h, s)
		}
		wg.Wait()
	}()
}

// linkView is a host's link health for the Hosts tab; nil for a host without one.
func (f *Fleet) linkView(host string) *fleetapi.HostLink {
	st, ok := f.links.set.Status(host)
	if !ok {
		return nil
	}
	v := &fleetapi.HostLink{Up: st.Up, Since: st.Since, Err: st.Err, Restarts: st.Restarts}
	f.links.mu.Lock()
	v.Synced, v.SyncErr = f.links.synced[host], f.links.syncErr[host]
	f.links.mu.Unlock()
	return v
}
