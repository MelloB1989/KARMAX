package chatmemory

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A directory of transcripts, read without memory: counts per outcome and
// every fact with its reason, and nothing written anywhere.
func TestDryRunDirectory(t *testing.T) {
	r := newCapRig(t, fixtures(capNow))
	flat := t.TempDir()
	files, _ := filepath.Glob(filepath.Join(r.dir, "projects", "*", "*.jsonl"))
	for _, f := range files {
		if strings.Contains(f, "s10-sdk") || strings.Contains(f, "s11-karmax") {
			continue // a dry run reads what it is given; these are excluded by List only
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(flat, filepath.Base(f)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"BUSY FACT", "FRESH FACT"} {
		r.model.Verdicts[f] = Verdict{Outcome: Drop, Reason: "made up"}
	}
	var out bytes.Buffer
	res, err := DryRun(context.Background(), flat, r.model, boundaryOf, &out)
	if err != nil {
		t.Fatal(err)
	}
	if res.Counts.Keep == 0 || res.Counts.Drop == 0 || res.Counts.Until == 0 || res.Counts.Refused == 0 {
		t.Fatalf("counts %+v: want every outcome", res.Counts)
	}
	text := out.String()
	for _, w := range []string{"keep", "until", "drop", "refused", "a decision", "The acme-shop checkout stays on Postgres"} {
		if !strings.Contains(text, w) {
			t.Errorf("dry run output lacks %q:\n%s", w, text)
		}
	}
	if strings.Contains(text, fakeKey) {
		t.Errorf("dry run printed a secret")
	}
	// Busy and fresh sessions are read too: a dry run has no pause to wait for.
	if !strings.Contains(text, "BUSY FACT") {
		t.Errorf("dry run skipped a busy session's file")
	}
}

func TestDryRunNeedsModel(t *testing.T) {
	if _, err := DryRun(context.Background(), t.TempDir(), nil, nil, &bytes.Buffer{}); err == nil {
		t.Fatal("dry run without a model ran")
	}
}
