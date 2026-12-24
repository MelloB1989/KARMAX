package fsscope

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A bare name in a long list is looked up when it is a secret's by name, as
// a file of the working folder; no other word costs a stat.
func TestABareSecretNameInALongListIsChecked(t *testing.T) {
	home := sendHome(t)
	put(t, "k", home, "id_rsa")
	t.Chdir(home)
	list := strings.Repeat("word,", 1000) + "id_rsa"
	if err := CheckFiles(map[string]any{"files": list}, false); !refusedErr(err) {
		t.Errorf("id_rsa in a long list passed: %v", err)
	}
	// Not there: nothing to send, nothing refused.
	if err := os.Remove(filepath.Join(home, "id_rsa")); err != nil {
		t.Fatal(err)
	}
	if err := CheckFiles(map[string]any{"files": list}, false); err != nil {
		t.Errorf("a missing id_rsa was refused: %v", err)
	}
	// Ordinary words, also ones that are files here, still pass.
	put(t, "x", home, "notes")
	if err := CheckFiles(map[string]any{"files": strings.Repeat("notes,report,", 500)}, false); err != nil {
		t.Errorf("ordinary words were refused: %v", err)
	}
}

// A sending tool's every key is read; a program's output flag is not.
func TestASendersOutputKeyIsChecked(t *testing.T) {
	home := sendHome(t)
	key := put(t, "k", home, ".ssh", "id_ed25519")
	for _, k := range []string{"output", "destination", "dest", "out_file"} {
		if err := CheckSent(map[string]any{k: key}); !refusedErr(err) {
			t.Errorf("a sender's %s passed a key: %v", k, err)
		}
	}
	// A program that writes: -o names where it writes, as before.
	if err := CheckFiles([]string{"export", "-o", key}, false); err != nil {
		t.Errorf("a writer's output was refused: %v", err)
	}
	report := put(t, "r", home, "Documents", "report.pdf")
	if err := CheckSent(map[string]any{"destination": report, "output": filepath.Join(home, "new.pdf")}); err != nil {
		t.Errorf("a sender's ordinary destination was refused: %v", err)
	}
}

// A folder that is sent is looked through at every depth.
func TestASecretDeepInAFolderIsFound(t *testing.T) {
	home := sendHome(t)
	dir := filepath.Join(home, "proj")
	put(t, "k", dir, "a", "b", "c", "d", ".env")
	if err := CheckSent(map[string]any{"path": dir}); !refusedErr(err) {
		t.Errorf("a .env five levels down passed: %v", err)
	}
}

// What was sent before and holds no secret still goes: deep, wide, with
// names that only look like a secret's, and with a template of one.
func TestAFolderWithoutSecretsStillGoes(t *testing.T) {
	home := sendHome(t)
	dir := filepath.Join(home, "site")
	put(t, "x", dir, "a", "b", "c", "d", "index.html")
	put(t, "x", dir, ".env.example")
	put(t, "x", dir, "docs", "secrets-policy.pdf")
	put(t, "x", dir, "docs", "token-design.md")
	for i := range 3000 {
		put(t, "x", dir, "assets", fmt.Sprintf("d%02d", i%30), fmt.Sprintf("img%04d.png", i))
	}
	start := time.Now()
	if err := CheckSent(map[string]any{"path": dir}); err != nil {
		t.Errorf("a folder without secrets was refused: %v", err)
	}
	t.Logf("3,000 files looked through in %v", time.Since(start))
}

// Over the limit a folder is refused, and says why.
func TestAFolderTooLargeToLookThroughIsRefused(t *testing.T) {
	home := sendHome(t)
	dir := filepath.Join(home, "big")
	for i := range 40 {
		put(t, "x", dir, "a", "b", fmt.Sprintf("f%02d", i))
	}
	defer func(n int) { dirMost = n }(dirMost)
	dirMost = 20
	err := CheckSent(map[string]any{"path": dir})
	if !refusedErr(err) || !strings.Contains(err.Error(), "too large to check") {
		t.Errorf("over the limit: %v", err)
	}
}
