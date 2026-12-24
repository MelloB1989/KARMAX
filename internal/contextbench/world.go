package contextbench

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// benchAgent is the agent id and memory namespace of the throwaway world.
const benchAgent = "contextbench"

// seedEpoch is when a fact without a date of its own was recorded.
var seedEpoch = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// World is a throwaway store seeded from a set: a private temporary folder
// with its own database, memory and home folder. Nothing outside it is read
// or written while the bench runs.
type World struct {
	Set     *Set
	Dir     string
	Home    string
	Store   *store.Store
	Factory *memory.ManagerFactory
	Scopes  *memory.Scopes
	// Org is the organisation's shared memory.
	Org *memory.Manager
	// remote, when set, is the GitLoom every manager of the world uses.
	remote *memory.GitLoomConfig
	// corrected has a fact that replaces another come as a correction of it.
	corrected bool
	facts     memory.FactsConfig
	decider   memory.Reconciler
	// tracer sees every GitLoom search; nil on KARMAX's own store.
	tracer *tracer
	log    *zap.Logger
}

// NewWorld builds and seeds a world for s, on KARMAX's own store.
func NewWorld(s *Set, log *zap.Logger) (*World, error) {
	return newWorldWith(s, Options{Log: log}, nil, nil)
}

// newWorldWith builds and seeds a world. With remote, its memory is that
// GitLoom namespace and the facts are written there through KARMAX's own
// write path; before runs between opening the world and seeding it.
func newWorldWith(s *Set, o Options, remote *memory.GitLoomConfig, before func(*World) error) (*World, error) {
	log := o.Log
	if log == nil {
		log = zap.NewNop()
	}
	dir, err := tempDir()
	if err != nil {
		return nil, err
	}
	w := &World{Set: s, Dir: dir, Home: filepath.Join(dir, "home"), remote: remote, corrected: o.Corrections, facts: o.Facts, decider: o.Decider, log: log}
	err = w.open()
	if err == nil && before != nil {
		err = before(w)
	}
	if err == nil {
		err = w.seed(o.Seed)
	}
	if err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}

// Fork is a copy of the world, for one case: whatever a builder writes while
// it runs (access counts, conversations, turns) cannot reach another case.
func (w *World) Fork() (*World, error) {
	dir, err := tempDir()
	if err != nil {
		return nil, err
	}
	f := &World{Set: w.Set, Dir: dir, Home: filepath.Join(dir, "home"), remote: w.remote, facts: w.facts, decider: w.decider, log: w.log}
	if err := os.CopyFS(dir, os.DirFS(w.Dir)); err == nil {
		err = f.open()
	} else {
		f.Close()
		return nil, err
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// settle closes the store, so its files can be copied whole.
func (w *World) settle() error {
	if w.Factory != nil {
		w.Factory.StopAll()
		w.Factory = nil
	}
	if w.Store == nil {
		return nil
	}
	err := w.Store.Close()
	w.Store = nil
	return err
}

func (w *World) open() error {
	memDir := filepath.Join(w.Home, ".karmax", "memory")
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return err
	}
	db, err := store.New(filepath.Join(w.Dir, "bench.db"), w.log)
	if err != nil {
		return err
	}
	w.Store = db
	w.Factory = memory.NewFactory(memDir, db, w.log)
	if w.decider != nil {
		w.Factory.UseReconciler(w.decider, memory.ReconcileConfig{Timeout: 10 * time.Minute})
	}
	if w.facts.Mode != memory.FactsOff {
		w.Factory.UseFacts(w.facts)
	}
	if w.remote != nil {
		w.Factory.UseGitLoom(*w.remote)
	}
	w.Scopes = memory.NewScopes(w.Factory, db, benchAgent, benchAgent, w.log)
	w.Org = w.Scopes.Global()
	return nil
}

func (w *World) seed(instead func(context.Context, *World) error) error {
	if w.Set.Profile != "" {
		if err := w.Org.WriteProfile(w.Set.Profile); err != nil {
			return fmt.Errorf("profile: %w", err)
		}
	}
	if err := w.seedDirectory(); err != nil {
		return err
	}
	if instead != nil {
		return instead(context.Background(), w)
	}
	replaces := w.replacements()
	for i, f := range w.Set.Facts {
		if _, later := replaces[f.ID]; later {
			continue // see correct
		}
		m := w.Org
		if f.Owner != "" {
			m = w.Scopes.ForMember(f.Owner)
		}
		e := memory.MemoryEntry{ID: benchAgent + "-" + f.ID, Role: "fact", Content: f.Text, Tags: f.Tags, Pinned: f.Pinned, Source: w.source(f)}
		if f.Occurred != "" {
			t, err := time.Parse("2006-01-02", f.Occurred)
			if err != nil {
				return fmt.Errorf("fact %s: occurred: %w", f.ID, err)
			}
			e.OccurredAt = t
		}
		if err := m.Write(e); err != nil {
			return fmt.Errorf("fact %s: %w", f.ID, err)
		}
		// The store keeps whole seconds, and a search breaks ties in map
		// order: facts written in the same second would rank at random. Each
		// gets its own time, from when it happened where that is known.
		created := seedEpoch.Add(time.Duration(i) * time.Minute)
		if !e.OccurredAt.IsZero() {
			created = e.OccurredAt.Add(time.Duration(i) * time.Minute)
		}
		if w.remote != nil {
			continue
		}
		if _, err := w.Store.DB().Exec(`UPDATE memory_entries SET created_at = ? WHERE id = ?`, created.UTC(), e.ID); err != nil {
			return fmt.Errorf("fact %s: time: %w", f.ID, err)
		}
	}
	if w.remote == nil {
		return w.correct(context.Background())
	}
	return nil // corrected once its facts can be found
}

// source is where a fact came from: what is in somebody's own memory, their
// chat with KARMAX. Of the rest a set says nothing, so it is the operator's.
func (w *World) source(f Fact) memory.Source {
	p, ok := w.Set.person(f.Owner)
	if !ok || p.Chat == "" {
		return memory.Internal("bench")
	}
	// No account: it is their chat through whichever one a case comes by.
	return memory.ChatSource(benchChannel, "", p.Chat, p.Chat, "", seedEpoch)
}

// seedDirectory says who writes from which chat, on every channel of the set.
func (w *World) seedDirectory() error {
	channels := map[string]bool{benchChannel: true}
	for _, c := range w.Set.Cases {
		channels[firstNonEmpty(c.Channel, benchChannel)] = true
	}
	for _, p := range w.Set.People {
		if p.Chat == "" {
			continue
		}
		for channel := range channels {
			if err := w.Store.MapMember(store.Member{ExternalKind: channel, ExternalID: p.Chat, Member: p.ID, Org: p.Org, Name: p.ID}); err != nil {
				return fmt.Errorf("person %s: %w", p.ID, err)
			}
		}
	}
	return nil
}

// replacements are the facts that reach the store as a correction, each with
// the fact it replaces.
func (w *World) replacements() map[string]Fact {
	out := map[string]Fact{}
	if !w.corrected {
		return out
	}
	for _, f := range w.Set.Facts {
		if f.SupersededBy != "" {
			out[f.SupersededBy] = f
		}
	}
	return out
}

// correct has every fact that replaces another take its place, as
// memory.correct does it: the old one is looked up, and what is found is
// corrected.
func (w *World) correct(ctx context.Context) error {
	replaces := w.replacements()
	for _, id := range sortedKeys(replaces) {
		was := replaces[id]
		now, _ := w.Set.fact(id)
		if _, chain := replaces[was.ID]; chain || was.Owner != now.Owner {
			return fmt.Errorf("fact %s: can only correct a fact of the same memory that corrects no other", id)
		}
		m := w.Org
		if was.Owner != "" {
			m = w.Scopes.ForMember(was.Owner)
		}
		found, err := m.As(memory.TheOperator).Search(ctx, memory.Query{Text: was.Text, TopK: 10})
		if err != nil {
			return fmt.Errorf("fact %s: %w", was.ID, err)
		}
		i := slices.IndexFunc(found, func(r memory.SearchResult) bool { return present(r.Entry.Content, was.needle()) })
		if i < 0 {
			return fmt.Errorf("fact %s: not found, so it cannot be corrected", was.ID)
		}
		if _, err := m.Correct(memory.WithSource(ctx, w.source(now)), found[i].Entry.ID, now.Text); err != nil {
			return fmt.Errorf("fact %s: correct: %w", was.ID, err)
		}
	}
	return nil
}

// memoryFS is a folder kept in memory, where the system has one. A builder
// under test may record its turn in the world's store; there it never
// reaches a disk.
const memoryFS = "/dev/shm"

// tempDir is a new private folder for a world, in memory when it can be.
func tempDir() (string, error) {
	if st, err := os.Stat(memoryFS); err == nil && st.IsDir() {
		if d, err := os.MkdirTemp(memoryFS, "contextbench-"); err == nil {
			return d, nil
		}
	}
	return os.MkdirTemp("", "contextbench-")
}

// Close removes the world.
func (w *World) Close() error {
	w.settle()
	if w.tracer != nil {
		w.tracer.Close()
	}
	return os.RemoveAll(w.Dir)
}
