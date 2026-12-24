package memory

import (
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// The tags a pack reads by are added while packs are on. Off, a memory's tags
// are stored to the byte as they were given.
func TestPackTags(t *testing.T) {
	for on, want := range map[string]string{
		"":  `["Mixed Case","pr:acme/site#4"," x "]`,
		"1": `["mixed case","pr:acme/site#4","x","work:w_1","repo:acme/site","pinned"]`,
	} {
		t.Setenv("KARMAX_MEMORY_PACK", on)
		st, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		f := NewFactory(t.TempDir(), st, zap.NewNop())
		t.Cleanup(f.StopAll)
		if err := f.For("a", "a").Write(MemoryEntry{ID: "m1", Role: "fact", Content: "Text.", Pinned: true,
			Tags: []string{"Mixed Case", "pr:acme/site#4", " x "}, Source: Source{Item: "w_1"}}); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := st.DB().QueryRow(`SELECT tags FROM memory_entries WHERE id = 'm1'`).Scan(&got); err != nil || got != want {
			t.Errorf("%q: %v %s, want %s", on, err, got, want)
		}
	}
}
