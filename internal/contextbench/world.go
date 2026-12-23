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
	log *zap.Logger
}

// NewWorld builds and seeds a world for s.
func NewWorld(s *Set, log *zap.Logger) (*World, error) {
	if log == nil {
		log = zap.NewNop()
	}
	dir, err := os.MkdirTemp("", "contextbench-")
	if err != nil {
		return nil, err
	}
	w := &World{Set: s, Dir: dir, Home: filepath.Join(dir, "home"), log: log}
	if err := w.build(); err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}

func (w *World) build() error {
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
	w.Scopes = memory.NewScopes(w.Factory, db, benchAgent, benchAgent, w.log)
	w.Org = w.Scopes.Global()
	if w.Set.Profile != "" {
		if err := w.Org.WriteProfile(w.Set.Profile); err != nil {
			return fmt.Errorf("profile: %w", err)
		}
	}
	for _, f := range w.Set.Facts {
		m := w.Org
		if f.Owner != "" {
			m = w.Scopes.ForMember(f.Owner)
		}
		e := memory.MemoryEntry{ID: benchAgent + "-" + f.ID, Role: "fact", Content: f.Text, Tags: f.Tags}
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
		if f.Pinned {
			if err := db.SetMemoryPinned(e.ID, true); err != nil {
				return fmt.Errorf("fact %s: pin: %w", f.ID, err)
			}
		}
	}
	return nil
}

// Close removes the world.
func (w *World) Close() error {
	if w.Store != nil {
		w.Store.Close()
	}
	return os.RemoveAll(w.Dir)
}
