package desk

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func procArgs2(argc uint32, rest string) []byte {
	return append(binary.LittleEndian.AppendUint32(nil, argc), rest...)
}

func TestParseProcArgs2(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		in   []byte
		want []string
	}{
		{"claude", procArgs2(3, "/usr/local/bin/node\x00\x00\x00\x00node\x00/home/op/.local/bin/claude\x00--resume\x00HOME=/home/op\x00PATH=/bin\x00"), []string{"node", "/home/op/.local/bin/claude", "--resume"}},
		{"shell", procArgs2(1, "/bin/zsh\x00-zsh\x00TERM=tmux\x00"), []string{"-zsh"}},
		{"empty arg", procArgs2(3, "/bin/sh\x00\x00sh\x00\x00x\x00"), []string{"sh", "", "x"}},
		{"no trailing nul", procArgs2(1, "/bin/sh\x00\x00sh"), []string{"sh"}},
		{"short", procArgs2(3, "/bin/sh\x00\x00sh\x00"), nil},
		{"no path end", procArgs2(1, "/bin/sh"), nil},
		{"truncated", []byte{1, 0}, nil},
	} {
		if got := parseProcArgs2(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLstart(t *testing.T) {
	t.Parallel()
	for sec, want := range map[int64]string{
		1798459200: "Mon Dec 28 12:00:00 2026",
		1796112005: "Tue Dec  1 08:00:05 2026",
	} {
		if got := lstart(sec); got != want {
			t.Errorf("lstart(%d) = %q, want %q", sec, got, want)
		}
	}
}

func TestParseLsof(t *testing.T) {
	t.Parallel()
	out := []byte("p20\nfcwd\nn/home/op\nf3\nn/home/op/.gemini/presence/b.lock\np10\nfcwd\nn/\nf4\nn/home/op/.gemini/presence/a.lock\npx\nn/ignored\n")
	got := parseLsof(out, []int{10, 20, 30})
	want := []string{"/", "/home/op/.gemini/presence/a.lock", "/home/op", "/home/op/.gemini/presence/b.lock"}
	if !slices.Equal(got, want) {
		t.Errorf("parseLsof = %q, want %q", got, want)
	}
	if got := parseLsof(nil, []int{1}); got != nil {
		t.Errorf("parseLsof(nil) = %q", got)
	}
}

// Claude Code on macOS writes procStart as ps's lstart, in UTC, from a
// clock ps reads apart from sysctl's: a second either way is the same start.
func TestSameStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		file, proc string
		want       bool
	}{
		{"Mon Dec 21 14:45:01 2026", lstart(1797864301), true},
		{"Mon Dec 21 14:45:01 2026", lstart(1797864302), true},
		{"Mon Dec 21 14:45:01 2026", lstart(1797864300), true},
		{"Mon Dec 21 14:45:01 2026", lstart(1797864303), false},
		{"Mon Dec 21 14:45:01 2026", lstart(1797864301 - 7*86400), false},
		{"Tue Dec 1 08:00:05 2026", "Tue Dec  1 08:00:05 2026", true},
		{"123456", "123456", true}, // linux's clock ticks: the same, or not at all
		{"123456", "123457", false},
		{"123456", "", false},
		{"Mon Dec 21 14:45:01 2026", "123456", false},
	} {
		if got := sameStart(c.file, c.proc); got != c.want {
			t.Errorf("sameStart(%q, %q) = %v, want %v", c.file, c.proc, got, c.want)
		}
	}
}

// The session file as Claude Code 2.x writes it on macOS 15.
func TestDarwinSessionFile(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("testdata/session-darwin.json")
	if err != nil {
		t.Fatal(err)
	}
	var s claudeSession
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	want := claudeSession{PID: 4242, ID: "0b6f3c2e-5d1a-4e8b-9c7f-2a4d6e8f0a1b", Status: "idle", StatusAt: 1797864360000,
		ProcStart: "Mon Dec 21 14:45:01 2026", Version: "2.1.0", Name: "app"}
	if s != want {
		t.Fatalf("decoded %+v, want %+v", s, want)
	}
	if !sessionID.MatchString(s.ID) || !peerName.MatchString(s.Name) {
		t.Errorf("id %q or name %q refused", s.ID, s.Name)
	}
	if !sameStart(s.ProcStart, lstart(1797864301)) {
		t.Errorf("procStart %q is not the process's start", s.ProcStart)
	}
}

func TestProcTable(t *testing.T) {
	t.Parallel()
	table := []proc{
		{pid: 1, ppid: 0, uid: 0, start: 100, comm: "launchd"},
		{pid: 90, ppid: 1, uid: 0, start: 110, comm: "loginwindow"}, // the login screen's, before anyone logs in
		{pid: 300, ppid: 1, uid: 501, start: 500, comm: "loginwindow"},
		{pid: 310, ppid: 1, uid: 502, start: 400, comm: "loginwindow"},
		{pid: 400, ppid: 300, uid: 501, start: 600, comm: "tmux"},
		{pid: 401, ppid: 400, uid: 501, start: 601, comm: "zsh"},
		{pid: 402, ppid: 400, uid: 501, start: 602, comm: "zsh"},
		{pid: 0, ppid: 0, comm: "kernel_task"},
	}
	kids := childrenOf(table)
	if got := kids[400]; !slices.Equal(got, []int{401, 402}) {
		t.Errorf("children of 400 = %v", got)
	}
	if got := kids[1]; !slices.Equal(got, []int{90, 300, 310}) {
		t.Errorf("children of 1 = %v", got)
	}
	if at, ok := loginStart(table, 501); !ok || at != 500 {
		t.Errorf("loginStart(501) = %d, %v; want 500", at, ok)
	}
	if _, ok := loginStart(table, 503); ok {
		t.Error("loginStart(503): a user not logged in has a login")
	}
}
