package selfcare

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const (
	// trialRuns is how many good runs prove a changed recipe.
	trialRuns = 3
	// TrialEvery is how often Trials is worth calling: a recipe that fails
	// every minute must not do so until the next check.
	TrialEvery = 30 * time.Second
	// sharedWithin is how near another loop's identical failure has to be for
	// the two to have one cause.
	sharedWithin = time.Hour
)

// Keeper keeps the last version of recipes and config, and puts a recipe back
// when one of its first three runs after a change fails.
type Keeper struct {
	st  *store.Store
	dir string
	log *zap.Logger
	mu  sync.Mutex
}

// NewKeeper keeps versions in dir, which must not be the recipes directory.
func NewKeeper(st *store.Store, dir string, log *zap.Logger) *Keeper {
	if log == nil {
		log = zap.NewNop()
	}
	return &Keeper{st: st, dir: dir, log: log}
}

// kept is which version of a file is in use. The versions themselves are files
// in the keeper's directory, where a session can read them.
type kept struct {
	Path string `json:"path"`
	Loop string `json:"loop,omitempty"` // that runs it, for a recipe
	Hash string `json:"hash"`           // in use
	Prev string `json:"prev,omitempty"` // to go back to
	// Trial: changed at At, and not yet proven by its runs.
	Trial bool  `json:"trial,omitempty"`
	At    int64 `json:"at"` // Unix milliseconds
}

func (k *Keeper) file(path, hash string) string {
	// Ends in the hash, so it is never taken for a recipe.
	return filepath.Join(k.dir, versionsOf(path)+hash)
}

func versionsOf(path string) string { return filepath.Base(path) + "." + digest(path)[:8] + "." }

func (k *Keeper) load() (map[string]*kept, error) {
	rows, err := loadRows[kept](k.st, "version")
	out := map[string]*kept{}
	for _, r := range rows {
		out[r.Path] = r
	}
	return out, err
}

func (k *Keeper) save(v *kept) error {
	row, err := rowOf("version", digest(v.Path), v.At, v)
	if err != nil {
		return err
	}
	return k.st.SaveSelfcare(row)
}

// Recipes notes the recipes as they are now. Every way of changing one ends in
// the directory being read again, so this is called there. One that does not
// parse is skipped: it is somebody's unfinished edit, and it does not run.
func (k *Keeper) Recipes(loaded []recipes.Loaded) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	known, err := k.load()
	if err != nil {
		return err
	}
	var errs []error
	for _, l := range loaded {
		if l.Err == nil && l.Recipe != nil {
			errs = append(errs, k.note(known[l.Path], l.Path, "recipe:"+l.Recipe.Name))
		}
	}
	return errors.Join(errs...)
}

// File notes a config file as it is now.
func (k *Keeper) File(path string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	known, err := k.load()
	if err != nil {
		return err
	}
	return k.note(known[path], path, "")
}

func (k *Keeper) note(v *kept, path, loop string) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	hash := digest(string(body))[:12]
	if v != nil && v.Hash == hash && v.Loop == loop {
		return nil
	}
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return err
	}
	if err := replace(k.file(path, hash), body, 0o600); err != nil {
		return err
	}
	now := time.Now()
	if v == nil {
		defer k.tidy(path, hash)
		return k.save(&kept{Path: path, Loop: loop, Hash: hash, At: now.UnixMilli()})
	}
	before, _ := os.ReadFile(k.file(path, v.Hash))
	v.Loop, v.At = loop, now.UnixMilli()
	switch {
	case hash == v.Hash:
		// Only the recipe's name for itself was read differently.
	case hash == v.Prev:
		// Somebody went back by hand.
		v.Hash, v.Prev, v.Trial = hash, "", false
	default:
		if !v.Trial {
			// One that is still on trial is not worth going back to.
			v.Prev = v.Hash
		}
		v.Hash, v.Trial = hash, loop != ""
	}
	if err := k.save(v); err != nil {
		return err
	}
	ch := changeOf(v, "changed", false)
	ch.Item = named(body, before)
	k.tidy(path, v.Hash, v.Prev)
	return saveChange(k.st, now, ch)
}

var reItem = regexp.MustCompile(`\bw_[0-9A-HJKMNP-TV-Z]{26}\b`)

// named is the work item a new version mentions and the one before did not:
// what the change was made for.
func named(now, before []byte) string {
	for _, id := range reItem.FindAllString(string(now), -1) {
		if !strings.Contains(string(before), id) {
			return id
		}
	}
	return ""
}

// tidy removes the versions of a file nothing can go back to any more. What
// it misses, it removes the next time.
func (k *Keeper) tidy(path string, keep ...string) {
	files, _ := os.ReadDir(k.dir)
	for _, f := range files {
		if hash, ok := strings.CutPrefix(f.Name(), versionsOf(path)); ok && !has(keep, hash) {
			_ = os.Remove(filepath.Join(k.dir, f.Name()))
		}
	}
}

func changeOf(v *kept, what string, restored bool) Change {
	ch := Change{Kind: "config", Files: []string{filepath.Base(v.Path)}, What: what + " to " + v.Hash, Restored: restored}
	if v.Loop != "" {
		ch.Kind, ch.Files = "recipe", []string{v.Loop}
	}
	return ch
}

// Trials looks at the runs of every recipe changed lately, and puts back the
// last version of one that failed.
func (k *Keeper) Trials(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	known, err := k.load()
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range known {
		if v.Trial && ctx.Err() == nil {
			errs = append(errs, k.trial(v))
		}
	}
	return errors.Join(errs...)
}

func (k *Keeper) trial(v *kept) error {
	runs, err := k.st.FirstRuns(v.Loop, time.UnixMilli(v.At), deferral, 20)
	if err != nil {
		return err
	}
	good := 0
	for _, r := range runs {
		if r.OK {
			if good++; good == trialRuns {
				v.Trial = false
				return k.save(v)
			}
			continue
		}
		shared, err := k.shared(r)
		if err != nil {
			return err
		}
		if shared {
			continue
		}
		k.log.Warn("a recipe failed soon after it was changed; its last version is back",
			zap.String("recipe", v.Loop), zap.String("kept", k.file(v.Path, v.Hash)), zap.String("error", Template(r.Error)))
		return k.restore(v)
	}
	return nil
}

// shared reports that another loop failed with the same error at about the
// same time. Then the cause is not in the recipe, and the run says nothing.
func (k *Keeper) shared(run store.PathOutcome) (bool, error) {
	near, err := k.st.RunOutcomes(run.At.Add(-sharedWithin), run.At.Add(sharedWithin))
	if err != nil {
		return false, err
	}
	for _, o := range near {
		if !o.OK && o.Name != run.Name && Template(o.Error) == Template(run.Error) {
			return true, nil
		}
	}
	return false, nil
}

// Restore puts back the version of a file that was in use before.
func (k *Keeper) Restore(path string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	known, err := k.load()
	if err != nil {
		return err
	}
	v := known[path]
	if v == nil || v.Prev == "" {
		return fmt.Errorf("no earlier version of %s is kept", path)
	}
	return k.restore(v)
}

func (k *Keeper) restore(v *kept) error {
	now, err := os.ReadFile(v.Path)
	if err != nil {
		return err
	}
	if digest(string(now))[:12] != v.Hash {
		return nil // changed again since; that version has its own trial
	}
	body, err := os.ReadFile(k.file(v.Path, v.Prev))
	if err != nil {
		return err
	}
	info, err := os.Stat(v.Path)
	if err != nil {
		return err
	}
	if err := replace(v.Path, body, info.Mode().Perm()); err != nil {
		return err
	}
	at := time.Now()
	v.Hash, v.Prev, v.Trial, v.At = v.Prev, "", false, at.UnixMilli()
	if err := k.save(v); err != nil {
		return err
	}
	return saveChange(k.st, at, changeOf(v, "put back", true))
}

// replace writes a file whole or not at all.
func replace(path string, body []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".karmax-*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(body)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
