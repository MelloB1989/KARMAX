package contextbench

import (
	"bytes"
	"context"
	"flag"
	"os"
	"testing"
	"time"
)

var updateBaseline = flag.Bool("update", false, "rewrite testdata/baseline.json from this run")

const baselinePath = "testdata/baseline.json"

// TestBaseline runs the bench on the made-up organisation and fails when any
// score is worse than the recorded baseline, or a case fails that did not.
// Today's leaks are in the baseline by category, as expected failures: fixing
// one shows as "fixed"; re-record with -update to lock the gain in.
func TestBaseline(t *testing.T) {
	if testing.Short() {
		t.Skip("runs every context builder over the whole made-up organisation")
	}
	s, err := FakeOrg()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	// The baseline is recorded over many runs, so it holds every case a
	// builder fails even some of the time; the check itself runs fewer.
	repeat := 1
	if *updateBaseline {
		repeat = 8
	}
	r, err := Run(ctx, s, Options{Repeat: repeat})
	if err != nil {
		t.Fatal(err)
	}
	r.Started = time.Time{}
	var table bytes.Buffer
	WriteReport(&table, r)
	t.Log("\n" + table.String())
	if *updateBaseline {
		if err := SaveResult(baselinePath, r); err != nil {
			t.Fatal(err)
		}
		os.Chmod(baselinePath, 0o644)
		return
	}
	base, err := LoadResult(baselinePath)
	if err != nil {
		t.Fatalf("%v (record one with: go test ./internal/contextbench -run TestBaseline -update -timeout 30m)", err)
	}
	d, err := Compare(base, r)
	if err != nil {
		t.Fatal(err)
	}
	var diff bytes.Buffer
	WriteDiff(&diff, d)
	if d.Worse() {
		t.Fatalf("context got worse than the baseline:\n%s", diff.String())
	}
	t.Log("\n" + diff.String())
}
