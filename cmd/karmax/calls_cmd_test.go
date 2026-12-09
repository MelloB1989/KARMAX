package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/callarchive"
)

func writeArchive(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	entries := []callarchive.IndexEntry{
		{Key: "abc123", CallID: "abc123", Date: "2026-11-02", Time: "10:15:00", Route: "landline", Direction: "outgoing",
			Peer: "+15550100123", DurationS: 20, Outcome: "brain hung up", Answered: true, Dir: "2026-11-02/101500_landline_outgoing_abc123"},
		{Key: "abd456", CallID: "abd456", Date: "2026-11-02", Time: "12:15:00", Route: "whatsapp", Direction: "incoming",
			Peer: "15550100124@s.whatsapp.example.com", PeerName: "Ada Example", DurationS: 75, Outcome: "call ended", Answered: true,
			Dir: "2026-11-02/121500_whatsapp_incoming_abd456"},
		{Key: "missed-20261102-111500", CallID: "missed-20261102-111500", Date: "2026-11-02", Time: "11:15:00", Route: "landline",
			Direction: "incoming", Outcome: "missed", Missed: true, Dir: "2026-11-02/111500_landline_incoming_missed-20261102-111500"},
	}
	var idx bytes.Buffer
	for _, e := range entries {
		b, _ := json.Marshal(e)
		idx.Write(append(b, '\n'))
		if err := os.MkdirAll(filepath.Join(dir, e.Dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "index.jsonl"), idx.Bytes(), 0o600)
	_ = os.WriteFile(filepath.Join(dir, entries[0].Dir, "transcript.md"), []byte("# Call on 2026-11-02 at 10:15:00\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, entries[2].Dir, "call.json"), []byte(`{"note":"no number"}`), 0o600)
	return dir
}

func TestCallsListNewestFirst(t *testing.T) {
	dir := writeArchive(t)
	entries, err := callarchive.ReadIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printCalls(&out, entries, 2)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "12:15:00") || !strings.Contains(lines[1], "Ada Example") ||
		!strings.Contains(lines[1], "1m 15s") || !strings.Contains(lines[2], "missed") {
		t.Fatalf("listing:\n%s", out.String())
	}
}

func TestCallsShow(t *testing.T) {
	dir := writeArchive(t)
	var out bytes.Buffer
	if err := showCall(&out, dir, "abc"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "# Call on 2026-11-02") || !strings.Contains(out.String(), "101500_landline_outgoing_abc123") {
		t.Fatalf("show:\n%s", out.String())
	}
	if err := showCall(&out, dir, "ab"); err == nil || !strings.Contains(err.Error(), "2 calls match") {
		t.Fatalf("an ambiguous prefix gave %v", err)
	}
	if err := showCall(&out, dir, "zzz"); err == nil {
		t.Fatal("an unknown id was shown")
	}
	out.Reset()
	if err := showCall(&out, dir, "missed"); err != nil || !strings.Contains(out.String(), "no transcript") || !strings.Contains(out.String(), "no number") {
		t.Fatalf("missed call show (%v):\n%s", err, out.String())
	}
}

func TestCallsArchiveReportFailsOnFailures(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := reportSweep(&out, &errOut, callarchive.Result{Archived: 2, Already: 5, Missed: 1}, false); err != nil {
		t.Fatal(err)
	}
	if out.String() != "archived: 2\nalready archived: 5\nmissed entries: 1\nfailed: 0\n" {
		t.Fatalf("report:\n%s", out.String())
	}
	if err := reportSweep(&out, &errOut, callarchive.Result{Failed: 1}, false); err == nil {
		t.Fatal("a failed sweep reported success")
	}
}
