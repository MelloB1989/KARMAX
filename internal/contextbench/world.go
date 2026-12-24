package contextbench

import (
	"fmt"
	"os"
	"path/filepath"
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
	// tracer sees every GitLoom search; nil on KARMAX's own store.
	tracer *tracer
	log    *zap.Logger
}

// NewWorld builds and seeds a world for s, on KARMAX's own store.
func NewWorld(s *Set, log *zap.Logger) (*World, error) {
	return newWorldWith(s, nil, log, nil)
}

// newWorldWith builds and seeds a world. With remote, its memory is that
// GitLoom namespace and the facts are written there through KARMAX's own
// write path; before runs between opening the world and seeding it.
func newWorldWith(s *Set, remote *memory.GitLoomConfig, log *zap.Logger, before func(*World) error) (*World, error) {
	if log == nil {
		log = zap.NewNop()
	}
	dir, err := tempDir()
	if err != nil {
		return nil, err
	}
	w := &World{Set: s, Dir: dir, Home: filepath.Join(dir, "home"), remote: remote, log: log}
	err = w.open()
	if err == nil && before != nil {
		err = before(w)
	}
	if err == nil {
		err = w.seed()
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
	f := &World{Set: w.Set, Dir: dir, Home: filepath.Join(dir, "home"), remote: w.remote, log: w.log}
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
	if w.remote != nil {
		w.Factory.UseGitLoom(*w.remote)
	}
	if mode := memory.FactsFromEnv(); mode != memory.FactsOff {
		w.Factory.UseFacts(memory.FactsConfig{Mode: mode, People: w.Set})
	}
	w.Scopes = memory.NewScopes(w.Factory, db, benchAgent, benchAgent, w.log)
	w.Org = w.Scopes.Global()
	return nil
}

func (w *World) seed() error {
	if w.Set.Profile != "" {
		if err := w.Org.WriteProfile(w.Set.Profile); err != nil {
			return fmt.Errorf("profile: %w", err)
		}
	}
	for i, f := range w.Set.Facts {
		m := w.Org
		if f.Owner != "" {
			m = w.Scopes.ForMember(f.Owner)
		}
		e := memory.MemoryEntry{ID: benchAgent + "-" + f.ID, Role: "fact", Content: f.Text, Tags: f.Tags, Source: memory.Internal("bench")}
		if memory.FactsFromEnv() != memory.FactsOff {
			e.Source = w.Set.told(f)
		}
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
		if f.Pinned {
			if err := w.Store.SetMemoryPinned(e.ID, true); err != nil {
				return fmt.Errorf("fact %s: pin: %w", f.ID, err)
			}
		}
	}
	return nil
}

// ownOrg stands for the operator's own company, which a set leaves unnamed.
const ownOrg = "own"

func (s *Set) known(p Person) memory.Person {
	org := p.Org
	if org == "" && p.Role != RoleOutsider {
		org = ownOrg
	}
	return memory.Person{ID: p.ID, Name: p.ID, Company: org}
}

// Who and Named make a Set the directory of its people (memory.Directory).
func (s *Set) Who(_, _, handle string) (memory.Person, bool) {
	for _, p := range s.People {
		if handle != "" && (handle == p.ID || handle == p.Chat) {
			return s.known(p), true
		}
	}
	return memory.Person{}, false
}

func (s *Set) Named(name string) (out []memory.Person) {
	if p, ok := s.person(name); ok {
		out = append(out, s.known(p))
	}
	return out
}

// told is who a fact was told, as far as a set says it: its owner, or all of
// the operator's company for one in the shared memory.
func (s *Set) told(f Fact) memory.Source {
	src := memory.Source{Channel: "bench", Conversation: "bench:" + f.ID, Audience: "bench:" + f.ID, Person: s.Operator, MessageID: f.ID}
	if f.Owner != "" {
		src.Told = []string{f.Owner, s.Operator}
	} else {
		src.OpenTo = ownOrg
	}
	return src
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
