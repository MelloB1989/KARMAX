package fsscope

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestReview06WhatPeopleSend(t *testing.T) {
	home := sendHome(t)
	for name, files := range map[string][]string{
		"screenshots":       {"Screenshot 2026-12-01 at 10.00.00.png", "a/Screenshot (2).png"},
		"a zip":             {"project.zip"},
		"reports":           {"token-usage.pdf", "secrets-policy.pdf", "keynote.pdf", "environment.md"},
		"a git project":     {".git/config", ".git/HEAD", "main.go", ".env.example", ".gitignore"},
		"design tokens":     {"src/tokens.json", "main.css"},
		"a package's cert":  {"node_modules/public-encrypt/test/test_key.pem", "index.js"},
		"a package's npmrc": {"node_modules/x/.npmrc", "index.js"},
		"a code folder":     {"internal/secrets/secrets.go"},
		"a keynote":         {"talk.key"},
	} {
		dir := filepath.Join(home, "send", name)
		for _, f := range files {
			put(t, "PK\x03\x04", dir, f)
		}
		if err := CheckSent(map[string]any{"path": dir}); err != nil {
			t.Errorf("HARMLESS refused, %s: %v", name, err)
		}
	}
	big := filepath.Join(home, "send", "big")
	for i := range 21000 {
		if i%500 == 0 {
			if err := os.MkdirAll(filepath.Join(big, "node_modules", fmt.Sprint(i/500)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(big, "node_modules", fmt.Sprint(i/500), fmt.Sprint(i, ".js")), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckSent(map[string]any{"path": big}); err != nil {
		t.Errorf("HARMLESS refused, 21,000 files: %v", err)
	}
}

func TestReview06WhatStillGetsThrough(t *testing.T) {
	home := sendHome(t)
	put(t, "x", home, "app", "conf", ".env")
	dir := filepath.Join(home, "send")
	put(t, "x", dir, "a.txt")
	if err := os.Symlink(filepath.Join(home, "app"), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := CheckSent(map[string]any{"path": dir}); !refusedErr(err) {
		t.Errorf("SECRET: .env in a linked folder: %v", err)
	}
	t.Chdir(home)
	put(t, "x", home, "proj", "conf", ".env")
	if err := CheckSent(map[string]any{"path": "proj"}); !refusedErr(err) {
		t.Errorf("SECRET: a folder by a relative path: %v", err)
	}
	if err := CheckSent(map[string]any{"path": "~/proj"}); !refusedErr(err) {
		t.Errorf("SECRET: a folder from ~: %v", err)
	}
	if err := CheckSent(map[string]any{"paths": []any{"file://" + filepath.Join(home, "proj")}}); !refusedErr(err) {
		t.Errorf("SECRET: a folder by file://: %v", err)
	}
}
