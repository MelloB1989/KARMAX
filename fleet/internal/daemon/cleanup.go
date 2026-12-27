package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/cleanup"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// The cleanup pass (fleet.yaml cleanup): what finished work left behind,
// deleted once nothing used it for cleanup.stale. internal/cleanup's script
// does the deleting, in each agent's container and, for the shared code's
// worktrees, here on fleetd's machine; session archives are fleetd's own.
// Work found nowhere else (changes not committed, commits no remote has) is
// never deleted: the scheduled pass keeps it and tells you once; fleetctl
// cleanup rescues a closed task's worktree to a rescue ref first
// (rescueKept), and keeps what it cannot rescue whole.

const (
	// cleanupSettle is how long after fleetd starts its first pass waits: a
	// restart brings every agent back at once.
	cleanupSettle = 15 * time.Minute
	// cleanupTimeout bounds a pass, and cleanupOne one place's part of it.
	cleanupTimeout = time.Hour
	cleanupOne     = 20 * time.Minute
)

// Places a pass reports besides agents.
const (
	cleanCode    = "code"    // the shared code's .worktrees/<agent>
	cleanArchive = "archive" // fleetd's session archives
)

// Cleanup runs a pass now and reports it; dry says what would go and
// deletes nothing. One pass runs at a time: while one does, ErrConflict.
func (f *Fleet) Cleanup(ctx context.Context, dry bool, now time.Time) (fleetapi.CleanupReport, error) {
	if !f.cleanMu.TryLock() {
		return fleetapi.CleanupReport{}, fmt.Errorf("%w: a cleanup pass is running; ask again when it is done", ErrConflict)
	}
	defer f.cleanMu.Unlock()
	// The pass is the fleet's, not the caller's: it runs to the end.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	return f.cleanup(ctx, dry, false, now), nil
}

// scheduleCleanup starts a pass when one is due (Tick). Only fleetd runs
// them on its own (Started is fleetd's).
func (f *Fleet) scheduleCleanup(ctx context.Context, now time.Time) {
	f.retryWorktrees(ctx, now)
	c := f.cfg.Cleanup
	if !c.On() || f.Started.IsZero() || now.Sub(f.Started) < cleanupSettle || now.Sub(f.lastCleanup) < c.Every {
		return
	}
	if !f.cleanMu.TryLock() {
		return // fleetctl cleanup is running one
	}
	f.lastCleanup = now
	f.cleanWG.Add(1)
	go func() {
		defer f.cleanWG.Done()
		defer f.cleanMu.Unlock()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		f.cleanup(cctx, false, true, now)
	}()
}

// lastCleanupAt is when the last pass that deleted ran, as the ledger has it.
func lastCleanupAt(db *ledger.DB) time.Time {
	evs, err := db.EventsWhere(ledger.EventQuery{Kinds: []string{"fleet.cleanup"}, Limit: 1, Newest: true})
	if err != nil || len(evs) == 0 {
		return time.Time{}
	}
	return evs[0].At
}

// cleanup runs a pass; scheduled is fleetd's own, which removes only what
// has nothing to lose.
func (f *Fleet) cleanup(ctx context.Context, dry, scheduled bool, now time.Time) fleetapi.CleanupReport {
	stale := f.cfg.Cleanup.Stale
	cut := now.Add(-stale)
	rep := fleetapi.CleanupReport{At: now, DryRun: dry, Stale: Dur(stale), Items: []fleetapi.CleanupItem{}, Skipped: []fleetapi.CleanupSkip{}}
	var mu sync.Mutex
	var looked []string // places whose every item this pass saw
	add := func(where string, items []fleetapi.CleanupItem, err error) {
		mu.Lock()
		defer mu.Unlock()
		for _, it := range items {
			it.Where = where
			rep.Items = append(rep.Items, it)
		}
		if err != nil {
			rep.Skipped = append(rep.Skipped, fleetapi.CleanupSkip{Where: where, Why: err.Error()})
			return
		}
		looked = append(looked, where)
	}

	// The containers: hosts at once, a host's agents one after another (a
	// pass walks gigabytes, and a host is someone's machine too).
	listed := f.listedSecrets(now)
	var free []string
	byHost := map[string][]string{}
	for _, a := range f.cfg.AgentNames() {
		if why := f.cleanupBusy(a); why != "" {
			rep.Skipped = append(rep.Skipped, fleetapi.CleanupSkip{Where: a, Why: why})
			continue
		}
		free = append(free, a)
		h := f.cfg.Agents[a].Host
		byHost[h] = append(byHost[h], a)
	}
	var wg sync.WaitGroup
	for _, agents := range byHost {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, a := range agents {
				// Asked again at its turn: the agents before it took a while.
				if why := f.cleanupBusy(a); why != "" {
					mu.Lock()
					rep.Skipped = append(rep.Skipped, fleetapi.CleanupSkip{Where: a, Why: why})
					mu.Unlock()
					continue
				}
				var items []fleetapi.CleanupItem
				err := panics.Caught("the cleanup of "+a, f.Log, func() error {
					mu := f.wtLock(a) // not while its tasks' worktrees are being rescued
					mu.Lock()
					defer mu.Unlock()
					var err error
					items, err = f.cleanContainer(ctx, a, cut, dry, listed[a])
					f.tellOver(a, a, err)
					items = f.rescueKept(ctx, a, items, cut, dry, scheduled, now)
					return err
				})
				add(a, items, err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		var items []fleetapi.CleanupItem
		var ran bool
		err := panics.Caught("the cleanup of the shared code", f.Log, func() (err error) {
			if items, err, ran = f.cleanSharedCode(ctx, free, cut, dry); ran {
				items = f.rescueKept(ctx, "", items, cut, dry, scheduled, now)
			}
			return err
		})
		if ran || errors.Is(err, panics.ErrPanicked) {
			add(cleanCode, items, err)
		}
	}()
	wg.Wait()
	items, err := f.cleanArchives(cut, dry, now)
	add(cleanArchive, items, err)

	sort.SliceStable(rep.Items, func(i, j int) bool {
		a, b := rep.Items[i], rep.Items[j]
		return a.Where < b.Where || a.Where == b.Where && a.Path < b.Path
	})
	sort.Slice(rep.Skipped, func(i, j int) bool { return rep.Skipped[i].Where < rep.Skipped[j].Where })
	for _, it := range rep.Items {
		if it.Action != fleetapi.CleanupKept {
			rep.Freed += it.Bytes
		}
	}
	if !dry {
		f.closeGone(ctx, now)
		f.recordCleanup(ctx, rep, looked, now)
	} else {
		f.recordListed(ctx, rep, now)
	}
	return rep
}

// listedFor is how long a dry run's list of secret files lets a pass
// delete them.
const listedFor = time.Hour

// recordListed is a dry run's secret files, by agent: a pass within
// listedFor may delete them, and no others. You are told which.
func (f *Fleet) recordListed(ctx context.Context, rep fleetapi.CleanupReport, now time.Time) {
	listed := map[string][]string{}
	for _, it := range rep.Items {
		if it.Action == fleetapi.CleanupWould && strings.Contains(it.Path, "/.secrets/") {
			listed[it.Where] = append(listed[it.Where], it.Path)
		}
	}
	b, _ := json.Marshal(listed)
	if err := f.db.AddEvent(ledger.Event{At: now, Kind: "fleet.cleanup.listed", Detail: string(b)}); err != nil {
		f.Log("ledger: event fleet.cleanup.listed: %v", err)
	}
	var all []string
	for _, a := range slices.Sorted(maps.Keys(listed)) {
		for _, p := range listed[a] {
			all = append(all, a+" "+p)
		}
	}
	if len(all) > 0 {
		f.alert(ctx, "", fmt.Sprintf("A cleanup dry run listed %d unused secret %s; a cleanup pass in the next %s deletes %s: %s",
			len(all), plural(len(all), "file", "files"), Dur(listedFor), plural(len(all), "it", "them"), strings.Join(all, "; ")))
	}
}

// listedSecrets is what the last dry run listed under .secrets, by agent,
// if it ran within listedFor.
func (f *Fleet) listedSecrets(now time.Time) map[string][]string {
	listed := map[string][]string{}
	evs, err := f.db.EventsWhere(ledger.EventQuery{Kinds: []string{"fleet.cleanup.listed"}, Limit: 1, Newest: true})
	if err == nil && len(evs) > 0 && now.Sub(evs[0].At) <= listedFor && !evs[0].At.After(now) {
		_ = json.Unmarshal([]byte(evs[0].Detail), &listed)
	}
	return listed
}

// cleanupBusy says why an agent's container is left alone this pass: a
// slot with a task, or at work (its slots share the container), or out of
// reach. "" is free.
func (f *Fleet) cleanupBusy(agent string) string {
	for _, w := range f.cfg.Workers() {
		if w.Agent != agent {
			continue
		}
		st := f.State(w.Name)
		switch {
		case st.Task != "":
			return w.Name + " has task " + st.Task
		case st.Phase == reconcile.Working:
			return w.Name + " is at work"
		case !st.UnreachableSince.IsZero():
			return "its host, " + w.Host + ", is out of reach"
		}
		open, err := f.db.Tasks(true, w.Name, 1)
		if err != nil {
			return "the ledger: " + err.Error()
		}
		if len(open) > 0 {
			return w.Name + " has task " + open[0].ID
		}
	}
	return ""
}

const (
	// boxSlack is how much sooner a script in a container ends than the docker
	// client here, whose end does not end the script: boxKill, and what docker
	// takes to start it.
	boxSlack = time.Minute
	// boxKill is how long what the script runs has to end once asked to.
	boxKill = 15 * time.Second
	// cleanLock (Fleet.cleanLock), in a container, is held by the script that deletes
	// there. It outlives fleetd and the connection to the container, as the script may.
	cleanLock = "/tmp/fleet-cleanup.lock"
	// cleanLocked is flock's exit when another holds the lock.
	cleanLocked = 75
)

// errStillCleaning is a script not started because an earlier one still runs in the container.
var errStillCleaning = errors.New("an earlier cleanup still runs there; tried again later")

// cleanBox runs one of the cleanup's scripts in a worker's container, with a
// time limit there that ends before ctx. One that deletes never runs beside another.
func (f *Fleet) cleanBox(ctx context.Context, worker, script string, args ...string) ([]byte, error) {
	left := cleanupOne
	if d, ok := ctx.Deadline(); ok {
		left = min(left, time.Until(d))
	}
	limit := (left - boxSlack).Truncate(time.Second)
	if limit < time.Second {
		return nil, fmt.Errorf("%s's container: no time left to start: %w", worker, context.DeadlineExceeded)
	}
	ctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	out, exit, err := f.runLimited(ctx, worker, limit, script == cleanup.Script || script == agent.RescueScript, script, args...)
	if err != nil && exit == cleanLocked {
		err = fmt.Errorf("%s's container: %w", worker, errStillCleaning)
	}
	return out, err
}

// runLimited is cleanBox's command: timeout ends the script and all it runs at
// limit; alone, flock refuses it while cleanLock is held. flock keeps the lock
// to itself (-o): a process the script leaves behind does not hold it.
func (f *Fleet) runLimited(ctx context.Context, worker string, limit time.Duration, alone bool, script string, args ...string) ([]byte, int, error) {
	argv := []string{"timeout", "-k", strconv.Itoa(int(boxKill / time.Second)), strconv.Itoa(int(limit / time.Second)), "sh", "-c", script, "sh"}
	if alone {
		argv = append([]string{"flock", "-n", "-o", "-E", strconv.Itoa(cleanLocked), f.cleanLock}, argv...)
	}
	var out bytes.Buffer
	at := time.Now()
	res, err := f.box(worker).Rsh(ctx, append(argv, args...), nil, &out)
	switch {
	case err != nil || res.Exit == 0:
	case res.Exit == 124, res.Exit == 137 && time.Since(at) >= limit: // timeout's, by TERM and by KILL
		err = fmt.Errorf("the script in %s's container did not end in %v and was stopped: %w", worker, limit, context.DeadlineExceeded)
	default:
		err = fmt.Errorf("exit %d: %s", res.Exit, clip(strings.TrimSpace(res.Stderr), 200))
	}
	return out.Bytes(), res.Exit, err
}

func (f *Fleet) cleanContainer(ctx context.Context, agent string, cut time.Time, dry bool, listed []string) ([]fleetapi.CleanupItem, error) {
	ctx, cancel := context.WithTimeout(ctx, cleanupOne)
	defer cancel()
	out, err := f.cleanIn(ctx, agent, cleanup.Script, cleanup.Work(cut, dry, listed...)...)
	items, perr := cleanup.Parse(out) // what it did before it failed is still said
	return items, errors.Join(err, perr)
}

// cleanSharedCode cleans the shared code's worktrees of the agents given,
// here: <code>/.worktrees/<agent>, and a slot's <agent>-<k> or <agent>:<k>.
// Nothing else under .worktrees is the cleanup's. ran is false when none
// of them has one.
func (f *Fleet) cleanSharedCode(ctx context.Context, agents []string, cut time.Time, dry bool) (items []fleetapi.CleanupItem, err error, ran bool) {
	root := filepath.Join(f.cfg.Code, ".worktrees")
	var dirs []string
	for _, a := range agents {
		names := []string{a}
		for k := 2; k <= f.cfg.Agents[a].Slots; k++ {
			names = append(names, a+"-"+strconv.Itoa(k), a+":"+strconv.Itoa(k))
		}
		for _, n := range names {
			d := filepath.Join(root, n)
			if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
				dirs = append(dirs, d)
			}
		}
	}
	if len(dirs) == 0 {
		return nil, nil, false
	}
	// One at a time: a git that hangs in one agent's ends that one's only.
	for _, d := range dirs {
		dctx, cancel := context.WithTimeout(ctx, cleanupOne)
		out, derr := f.cleanHere(dctx, cleanup.Dirs(cut, dry, d)...)
		cancel()
		got, perr := cleanup.Parse(out)
		items = append(items, got...)
		if derr = errors.Join(derr, perr); derr != nil {
			f.tellOver("", d, derr)
			err = errors.Join(err, fmt.Errorf("%s: %w", d, derr))
		}
	}
	return items, err, true
}

// cleanArchives deletes the session archives made before cut, but never one
// whose task is still open: it may yet be restored for it.
func (f *Fleet) cleanArchives(cut time.Time, dry bool, now time.Time) ([]fleetapi.CleanupItem, error) {
	all, err := archive.List(f.archiveRoot(), time.Time{})
	if err != nil {
		return nil, err
	}
	var items []fleetapi.CleanupItem
	for _, m := range all {
		if !m.ArchivedAt.Before(cut) {
			continue
		}
		if m.Task != "" {
			t, err := f.db.Task(m.Task)
			if err != nil && !errors.Is(err, sql.ErrNoRows) || err == nil && t.Closed.IsZero() {
				continue
			}
		}
		dir, err := archive.Dir(f.archiveRoot(), m.ID)
		if err != nil {
			continue
		}
		it := fleetapi.CleanupItem{Path: m.ID, Bytes: dirBytes(dir), Action: fleetapi.CleanupWould,
			Why: "a session archived " + Dur(now.Sub(m.ArchivedAt)) + " ago, its task closed"}
		if m.Task == "" {
			it.Why = "a session archived " + Dur(now.Sub(m.ArchivedAt)) + " ago, on no task"
		}
		if !dry {
			it.Action = fleetapi.CleanupDeleted
			if err := os.RemoveAll(dir); err != nil {
				it.Action, it.Why = fleetapi.CleanupKept, cleanup.NotDeleted+": "+err.Error()
			}
		}
		items = append(items, it)
	}
	return items, nil
}

func dirBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// recordCleanup is a pass's event, and tells you, once each, of what it kept
// because it holds work found nowhere else.
func (f *Fleet) recordCleanup(ctx context.Context, rep fleetapi.CleanupReport, looked []string, now time.Time) {
	freedBy := map[string]int64{}
	kept := []fleetapi.CleanupItem{}
	still := map[string][]string{}
	for _, it := range rep.Items {
		switch it.Action {
		case fleetapi.CleanupDeleted:
			freedBy[it.Where] += it.Bytes
		case fleetapi.CleanupKept:
			kept = append(kept, it)
			still[it.Where] = append(still[it.Where], it.Path)
		}
	}
	b, _ := json.Marshal(map[string]any{"freed_bytes": rep.Freed, "freed_by": freedBy, "kept": kept, "skipped": rep.Skipped})
	// At the pass's time, not the write's: the next fleetd reads it as when
	// the last pass ran.
	if err := f.db.AddEvent(ledger.Event{At: now, Kind: "fleet.cleanup", Detail: string(b)}); err != nil {
		f.Log("ledger: event fleet.cleanup: %v", err)
	}
	f.touch()
	for _, p := range looked {
		if err := f.db.ForgetKept(p, still[p]); err != nil {
			f.Log("ledger: cleanup kept: %v", err)
		}
	}
	var tell []string
	for _, it := range kept {
		if strings.HasPrefix(it.Why, cleanup.NotDeleted) || it.Why == cleanup.SecretUnlisted {
			continue
		}
		if first, err := f.db.KeptTold(it.Where, it.Path, now); err != nil {
			f.Log("ledger: cleanup kept: %v", err)
		} else if first {
			tell = append(tell, fmt.Sprintf("%s %s (%s)", it.Where, it.Path, it.Why))
		}
	}
	if len(tell) > 0 {
		f.alert(ctx, "", fmt.Sprintf("The fleet's cleanup kept %d unused %s holding work found nowhere else; push the work, or delete them once you have what you need: %s",
			len(tell), plural(len(tell), "item", "items"), strings.Join(tell, "; ")))
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
