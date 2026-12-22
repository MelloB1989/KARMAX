package desk

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDirStamp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		sessions bool
		write    string
		wake     bool
	}{
		{"session file", true, "4242.json", true},
		{"key file", true, "4242.key", false},
		{"temp file", true, ".4242.json.tmp", false},
		{"note", false, "app", true},
		{"note's temp file", false, ".app.tmp", false},
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "1.json"), []byte("{}"), 0o600)
		before := dirStamp(dir, c.sessions)
		os.WriteFile(filepath.Join(dir, c.write), []byte("{}"), 0o600)
		if got := !maps.Equal(before, dirStamp(dir, c.sessions)); got != c.wake {
			t.Errorf("%s: wakes %v, want %v", c.name, got, c.wake)
		}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "1.json")
	os.WriteFile(p, []byte("{}"), 0o600)
	before := dirStamp(dir, true)
	os.WriteFile(p+".new", []byte(`{"status":"busy"}`), 0o600)
	os.Chtimes(p+".new", time.Now(), time.Now().Add(time.Second))
	os.Rename(p+".new", p)
	if maps.Equal(before, dirStamp(dir, true)) {
		t.Error("a session file replaced does not wake")
	}
}
