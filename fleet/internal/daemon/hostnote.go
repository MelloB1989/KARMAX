package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// noAnswer is a command cut short at its deadline: "no answer in 30s".
type noAnswer struct{ after time.Duration }

func (e noAnswer) Error() string { return "no answer in " + Dur(e.after) }
func (e noAnswer) Unwrap() error { return context.DeadlineExceeded }

// hostNote is what is wrong with a build host; the zero note is nothing.
type hostNote struct {
	kind   string // what a change is judged by: the text may differ at every probe
	text   string
	asleep bool // stopped, and a job that needs it wakes it: a state, not an error
}

// probeNote reads a build host's failed probe. busy is whether a job runs there.
func (f *Fleet) probeNote(name string, err error, busy bool) hostNote {
	bh, _ := f.buildHostCfg(name)
	n := f.hostError(name, err)
	if n.kind != "no answer" || len(bh.Wake) == 0 || busy {
		return n
	}
	if failed, _ := f.wakeFailed(name); failed {
		return hostNote{kind: "wake", text: n.text + " and its last wake failed: check its wake command"}
	}
	return hostNote{kind: "asleep", asleep: true}
}

// hostError is a failed docker command on a build host as one line that says what to do.
func (f *Fleet) hostError(name string, err error) hostNote {
	h, sc, _ := f.buildHost(name)
	text := err.Error()
	has := func(subs ...string) bool {
		return slices.ContainsFunc(subs, func(s string) bool { return strings.Contains(strings.ToLower(text), s) })
	}
	var na noAnswer
	switch {
	case has("unable to find image", "no such image"):
		return hostNote{kind: "image " + sc.Image, text: "image " + sc.Image + " not on " + name + ": " + f.shipCommand(h, sc.Image)}
	case errors.As(err, &na):
		return hostNote{kind: "no answer", text: na.Error()}
	case errors.Is(err, context.DeadlineExceeded):
		return hostNote{kind: "no answer", text: "no answer in time"}
	case has("permission denied (", "host key verification failed", "too many authentication failures"):
		return hostNote{kind: "ssh", text: "ssh to " + name + " was refused: check its key and host key"}
	case has("timed out", "no route to host"):
		return hostNote{kind: "no answer", text: "no answer: ssh could not connect"}
	case has("cannot connect to the docker daemon", "connection refused", "permission denied while trying to connect"):
		return hostNote{kind: "docker", text: "docker refused: check `" + strings.Join(h.Exec, " ") + " version`"}
	}
	return hostNote{kind: "other", text: clip(oneLine(f.redactSecrets(text)), 300)}
}

// shipCommand puts image on build host h; `image ship` knows only the machines under hosts.
func (f *Fleet) shipCommand(h sched.Host, image string) string {
	for _, n := range f.cfg.HostNames() {
		if n != h.Name && !slices.Equal(f.cfg.Hosts[n].Exec, h.Exec) {
			continue
		}
		if image == f.cfg.Image {
			return "fleetctl image ship " + n
		}
		return "fleetctl image ship " + n + " --tag " + image
	}
	return "docker save " + image + " | " + strings.Join(h.Exec, " ") + " load"
}

// noteHost records a build host's note in notes and reports whether it changed.
func (s *schedState) noteHost(notes map[string]hostNote, name string, n hostNote) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := notes[name]
	notes[name] = n
	return was.kind != n.kind
}

// busyHosts is the build hosts a job is placed on: those should be up.
func (f *Fleet) busyHosts() map[string]bool {
	jobs, err := f.db.Jobs(ledger.JobQuery{States: []string{ledger.JobStarting, ledger.JobRunning}, Limit: 1000})
	if err != nil {
		f.Log("ledger: jobs: %v", err)
	}
	busy := map[string]bool{}
	for _, j := range jobs {
		busy[j.Host] = true
	}
	return busy
}

// buildHostState is one build host as its last probe and sweep left it.
func (f *Fleet) buildHostState(name string, now time.Time) fleetapi.BuildHostState {
	s := &f.sched
	s.mu.Lock()
	seen, probe, sweep := s.seen[name], s.probe[name], s.sweep[name]
	s.mu.Unlock()
	bh, _ := f.buildHostCfg(name)
	st := fleetapi.BuildHostState{Name: name, Disabled: bh.Disabled, SeenAt: seen, Waking: f.WakeNote(name) != ""}
	st.Asleep = probe.asleep && !st.Waking
	st.Reachable = !probe.asleep && !seen.IsZero() && now.Sub(seen) < 3*f.cfg.Compute.Every+time.Minute
	if !probe.asleep {
		st.Error = firstNonEmpty(probe.text, sweep.text)
	}
	return st
}

// tickHostErrs puts the build hosts' errors among the tick's; one asleep has none.
func (f *Fleet) tickHostErrs(now time.Time) {
	for _, name := range f.buildHostNames() {
		if st := f.buildHostState(name, now); st.Error != "" && !st.Waking && !st.Disabled {
			f.tickErr("build host " + name + ": " + st.Error)
		}
	}
}

// buildHostOf is the build host that is the same machine as host, when fleetd probes build hosts.
func (f *Fleet) buildHostOf(host string) (string, config.BuildHost, bool) {
	if !f.cfg.Compute.On() {
		return "", config.BuildHost{}, false
	}
	if bh, ok := f.buildHostCfg(host); ok {
		return host, bh, true
	}
	for _, n := range f.buildHostNames() {
		if bh, _ := f.buildHostCfg(n); slices.Equal(bh.Exec, f.cfg.Hosts[host].Exec) {
			return n, bh, true
		}
	}
	return "", config.BuildHost{}, false
}

// hostStats reads host's docker stats. A build host gets no longer than a probe, for
// the probes run later in the same tick, and its silence is theirs to report. One that
// can be woken is asked only once a probe has found it up.
func (f *Fleet) hostStats(ctx context.Context, host string) ([]ledger.HostSample, error) {
	name, bh, build := f.buildHostOf(host)
	if build {
		f.sched.mu.Lock()
		down, probed := f.sched.down[name]
		f.sched.mu.Unlock()
		if len(bh.Wake) > 0 && (down || !probed) {
			return nil, nil
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, probeTimeout)
		defer cancel()
	}
	start := time.Now()
	samples, err := f.HostStats(ctx, host)
	if err != nil && (errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)) {
		if build {
			return nil, nil
		}
		err = noAnswer{time.Since(start)}
	}
	return samples, err
}
