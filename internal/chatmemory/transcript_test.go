package chatmemory

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatlog"
)

func readFixture(t *testing.T, id string) Transcript {
	t.Helper()
	dir := t.TempDir()
	now := time.Now()
	ss := fixtures(now)
	writeFixtures(t, dir, ss)
	for _, s := range ss {
		if s.id == id {
			tr, err := ReadTranscript(filepath.Join(dir, "projects", chatlog.Slug(s.cwd), id+".jsonl"))
			if err != nil {
				t.Fatalf("read %s: %v", id, err)
			}
			return tr
		}
	}
	t.Fatalf("no fixture %s", id)
	return Transcript{}
}

func texts(tr Transcript) string {
	var b []string
	for _, x := range tr.Turns {
		b = append(b, x.Role+":"+x.Text)
	}
	return strings.Join(b, "\n")
}

func TestReadTranscriptProseOnly(t *testing.T) {
	tr := readFixture(t, "s09-commands")
	if len(tr.Turns) != 0 {
		t.Fatalf("a session that only ran commands has no prose, got:\n%s", texts(tr))
	}
}

func TestReadTranscriptSkipsCompactSummary(t *testing.T) {
	tr := readFixture(t, "s05-compacted")
	if got := texts(tr); strings.Contains(got, "Redis") || !strings.Contains(got, "changelog") {
		t.Fatalf("compaction summary read or turns lost:\n%s", got)
	}
}

func TestReadTranscriptCutMidLine(t *testing.T) {
	tr := readFixture(t, "s06-cut")
	if !tr.Cut || len(tr.Turns) != 2 {
		t.Fatalf("cut=%v turns=%d, want cut and 2 whole turns", tr.Cut, len(tr.Turns))
	}
}

func TestReadTranscriptKeepsEachTurnsSession(t *testing.T) {
	tr := readFixture(t, "s04-resumed")
	if len(tr.Turns) != 4 || tr.Turns[0].Session != "s03-first" || tr.Turns[3].Session != "s04-resumed" {
		t.Fatalf("turns: %+v", tr.Turns)
	}
}

func TestReadTranscriptEmpty(t *testing.T) {
	tr := readFixture(t, "s02-empty")
	if len(tr.Turns) != 0 || tr.Cut {
		t.Fatalf("empty: %+v", tr)
	}
}

func TestReadTranscriptDirectories(t *testing.T) {
	tr := readFixture(t, "s07-two")
	if tr.Turns[0].Cwd != dirAcme || tr.Turns[3].Cwd != dirPersonal {
		t.Fatalf("cwd per turn lost: %+v", tr.Turns)
	}
}
