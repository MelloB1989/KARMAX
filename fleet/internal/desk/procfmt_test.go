package desk

import (
	"encoding/binary"
	"slices"
	"testing"
)

func procArgs2(argc uint32, rest string) []byte {
	return append(binary.LittleEndian.AppendUint32(nil, argc), rest...)
}

func TestParseProcArgs2(t *testing.T) {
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
