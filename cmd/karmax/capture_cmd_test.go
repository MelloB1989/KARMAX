package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaptureDryRunPrintsOutcomes(t *testing.T) {
	dir := t.TempDir()
	line := func(v map[string]any) string { b, _ := json.Marshal(v); return string(b) + "\n" }
	tr := line(map[string]any{"type": "user", "uuid": "u1", "sessionId": "s1", "cwd": "/home/op/code/shop",
		"timestamp": "2026-12-20T10:00:00Z", "message": map[string]any{"role": "user", "content": "We use Postgres for the shop."}})
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(tr), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(t.TempDir(), "rec.json")
	os.WriteFile(rec, []byte(`{"proposals":{"s1/u1":[{"fact":"The shop runs on Postgres.","basis":"said"}]},"verdicts":{"The shop runs on Postgres.":{"outcome":"keep","reason":"a decision"}}}`), 0o600)
	cmd := newCaptureCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--dry-run", dir, "--recorded", rec})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "keep 1") || !strings.Contains(s, "The shop runs on Postgres.") || !strings.Contains(s, "a decision") {
		t.Fatalf("out %q", s)
	}
}

func TestCaptureNeedsDryRunAndRecording(t *testing.T) {
	cmd := newCaptureCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"--dry-run", t.TempDir()})
	if err := cmd.Execute(); err == nil {
		t.Fatal("ran without a model")
	}
	cmd = newCaptureCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err == nil {
		t.Fatal("ran without --dry-run")
	}
}
