package chatmemory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/chatlog"
	"github.com/MelloB1989/karmax/internal/memory"
)

// autoStore is a memory that keeps handles, for the auto-memory tests.
type autoStore struct {
	byHandle map[string]memory.MemoryEntry
	n        int
	saves    int
}

func (a *autoStore) Save(_ context.Context, e memory.MemoryEntry) (memory.Saved, error) {
	a.saves++
	for h, x := range a.byHandle {
		if x.Content == e.Content {
			return memory.Saved{State: memory.SaveSame, Of: h}, nil
		}
	}
	a.n++
	h := "h" + string(rune('0'+a.n))
	a.byHandle[h] = e
	return memory.Saved{State: memory.SaveStored, ID: h}, nil
}

func (a *autoStore) Update(_ context.Context, h, content string) error {
	e := a.byHandle[h]
	e.Content = content
	a.byHandle[h] = e
	return nil
}

func (a *autoStore) ForgetFact(_ context.Context, h string) (bool, error) {
	_, ok := a.byHandle[h]
	delete(a.byHandle, h)
	return ok, nil
}

type memState struct{ files map[string]AutoFile }

func (m *memState) Load() (map[string]AutoFile, error) { return m.files, nil }
func (m *memState) Store(f map[string]AutoFile) error  { m.files = f; return nil }

func writeAuto(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func autoFile(name, desc, body string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\nmetadata:\n  type: project\n---\n\n" + body + "\n"
}

func TestAutoMemoryFiles(t *testing.T) {
	claude := t.TempDir()
	proj := filepath.Join(claude, "projects", chatlog.Slug(dirAcme))
	mem := filepath.Join(proj, "memory")
	// A transcript says which directory the project is.
	writeFixtures(t, claude, []session{{id: "a1", cwd: dirAcme, ended: capNow, lines: []rec{userLine("a1", "u", dirAcme, capT0, "hi")}}})
	writeAuto(t, mem, "MEMORY.md", "- [Deploys](deploys.md) — weekdays only\n")
	writeAuto(t, mem, "deploys.md", autoFile("deploys", "when acme-shop deploys", "acme-shop deploys only on weekdays."))
	writeAuto(t, mem, "db.md", autoFile("database", "the database", "The checkout database is Postgres."))
	writeAuto(t, mem, "key.md", autoFile("key", "a key", "The deploy key is "+fakeKey))

	store := &autoStore{byHandle: map[string]memory.MemoryEntry{}}
	state := &memState{}
	a := &AutoMemory{ClaudeDir: claude, Boundary: boundaryOf, Exclude: []string{dirKarmax}, Mem: store, State: state}
	res, err := a.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(store.byHandle) != 2 || res.Added != 2 || res.Refused != 1 {
		t.Fatalf("first sync: %+v, store %v", res, store.byHandle)
	}
	for _, e := range store.byHandle {
		if strings.Contains(e.Content, fakeKey) {
			t.Fatal("a key reached memory")
		}
		if e.Source.Boundary != "acme" || e.Source.Channel != AutoMemoryChannel {
			t.Errorf("source = %+v", e.Source)
		}
		var tagged bool
		for _, tg := range e.Tags {
			tagged = tagged || strings.HasPrefix(tg, "claude-memory:")
		}
		if !tagged {
			t.Errorf("no claude-memory tag: %v", e.Tags)
		}
	}

	// Nothing changed: nothing written.
	saves := store.saves
	if res, _ = a.Sync(context.Background()); res.Added+res.Changed+res.Forgotten != 0 || store.saves != saves {
		t.Fatalf("unchanged sync wrote: %+v", res)
	}

	// Changed text replaces; a renamed file is the same memory; a deleted one is forgotten.
	writeAuto(t, mem, "deploys.md", autoFile("deploys", "when acme-shop deploys", "acme-shop deploys on weekdays and never on a Friday."))
	if err := os.Rename(filepath.Join(mem, "db.md"), filepath.Join(mem, "database.md")); err != nil {
		t.Fatal(err)
	}
	if res, err = a.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if res.Changed != 1 || res.Added != 0 || res.Forgotten != 0 || len(store.byHandle) != 2 {
		t.Fatalf("change+rename: %+v, store %v", res, store.byHandle)
	}
	var friday bool
	for _, e := range store.byHandle {
		friday = friday || strings.Contains(e.Content, "never on a Friday")
	}
	if !friday {
		t.Error("changed text did not replace the memory")
	}
	if err := os.Remove(filepath.Join(mem, "deploys.md")); err != nil {
		t.Fatal(err)
	}
	if res, _ = a.Sync(context.Background()); res.Forgotten != 1 || len(store.byHandle) != 1 {
		t.Fatalf("delete: %+v, store %v", res, store.byHandle)
	}
}

func TestAutoMemorySkipsExcluded(t *testing.T) {
	claude := t.TempDir()
	mem := filepath.Join(claude, "projects", chatlog.Slug(dirKarmax), "memory")
	writeFixtures(t, claude, []session{{id: "k1", cwd: dirKarmax, ended: capNow, lines: []rec{userLine("k1", "u", dirKarmax, capT0, "hi")}}})
	writeAuto(t, mem, "x.md", autoFile("x", "x", "KARMAX's own note."))
	store := &autoStore{byHandle: map[string]memory.MemoryEntry{}}
	a := &AutoMemory{ClaudeDir: claude, Exclude: []string{dirKarmax}, Mem: store, State: &memState{}}
	if _, err := a.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.byHandle) != 0 {
		t.Fatalf("read KARMAX's own memory: %v", store.byHandle)
	}
}
