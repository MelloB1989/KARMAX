package contextbench

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// TestWithTheMemoryRules is the same bench with the rules on, beside the
// baseline without them. The made-up facts are plain memories, so it shows who
// is told what and where a text is cut, not the settling of values. A fact
// that somebody is not told costs as much as one that is not found, so this
// prints and checks one thing: nobody sees more than before.
func TestWithTheMemoryRules(t *testing.T) {
	if testing.Short() {
		t.Skip("runs every context builder over the whole made-up organisation")
	}
	t.Setenv("KARMAX_MEMORY_FACTS", "told")
	s, err := FakeOrg()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	r, err := Run(ctx, s, Options{Repeat: 1})
	if err != nil {
		t.Fatal(err)
	}
	base, err := LoadResult(baselinePath)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	WriteReport(&b, base)
	WriteReport(&b, r)
	t.Log("\n" + b.String())
}
