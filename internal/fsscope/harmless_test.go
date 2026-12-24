package fsscope

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// zipOf writes a zip holding files of these names.
func zipOf(t *testing.T, path string, names ...string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, n := range names {
		x, err := w.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = x.Write([]byte("x"))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	return path
}

// What holds no secret goes; what holds one, however it is put, does not.
func TestHarmlessGoesAndSecretsDoNot(t *testing.T) {
	home := sendHome(t)
	// node_modules, vendor and .git/objects are looked through but not
	// counted, so the project below is under this limit.
	old := dirMost
	dirMost = 20
	t.Cleanup(func() { dirMost = old })
	pem := "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	private := "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n"
	cases := []struct {
		name  string
		make  func() any // the input of a tool that sends
		allow bool
	}{
		{"a project with node_modules", func() any {
			p := filepath.Join(home, "app")
			put(t, "{}", p, "package.json")
			for i := range 30 {
				put(t, "x", p, "node_modules", "pkg"+strings.Repeat("x", i%5), "index.js")
			}
			put(t, "x", p, ".git", "objects", "ab", "cdef")
			put(t, "x", p, "vendor", "lib", "a.go")
			return map[string]any{"path": p}
		}, true},
		{"a public certificate", func() any { return map[string]any{"file": put(t, pem, home, "certs", "site.crt")} }, true},
		{"a public .pem", func() any { return map[string]any{"file": put(t, pem, home, "certs", "chain.pem")} }, true},
		{"design tokens", func() any {
			return map[string]any{"file": put(t, `{"color":{"primary":{"value":"#336699"}},"spacing":{"sm":{"value":"4px"}}}`, home, "design", "tokens.json")}
		}, true},
		{"a Keynote file", func() any {
			return map[string]any{"file": zipOf(t, filepath.Join(home, "talks", "launch.key"), "Index.zip", "Data/image.png")}
		}, true},
		{"plain text in a folder named secrets", func() any {
			return map[string]any{"file": put(t, "The plan for spring.", home, "app", "secrets", "plan.txt")}
		}, true},
		{"a code folder named secrets", func() any {
			p := filepath.Join(home, "code", "app", "secrets")
			put(t, "package secrets\n\nfunc Load() {}\n", p, "load.go")
			return map[string]any{"path": filepath.Dir(p)}
		}, true},

		{"an .npmrc with a token", func() any {
			p := filepath.Join(home, "app2")
			put(t, "{}", p, "package.json")
			put(t, "//registry.npmjs.org/:_authToken=npm_abcdefghijklmnopqrstuvwxyz0123456789\n", p, ".npmrc")
			return map[string]any{"path": p}
		}, false},
		{"a private key in a .pem", func() any { return map[string]any{"file": put(t, private, home, "certs", "site-key.pem")} }, false},
		{"a private key as .key", func() any { return map[string]any{"file": put(t, private, home, "certs", "server.key")} }, false},
		{"tokens.json with a token", func() any {
			return map[string]any{"file": put(t, `{"github":"ghp_Xq8rT2vLm9KpZw4NbY7cHd3JfS6gUa1eRo0i"}`, home, "conf", "tokens.json")}
		}, false},
		{"a link in a folder to a secret place", func() any {
			p := filepath.Join(home, "share")
			put(t, "x", p, "readme.txt")
			put(t, "k", home, ".ssh", "id_ed25519")
			if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(p, "keys")); err != nil {
				t.Fatal(err)
			}
			return map[string]any{"path": p}
		}, false},

		{"a zip that lists a secret", func() any {
			return map[string]any{"file": zipOf(t, filepath.Join(home, "out", "backup.zip"), "notes.txt", "home/.ssh/id_rsa")}
		}, false},
		{"a zip that lists an .env", func() any {
			return map[string]any{"file": zipOf(t, filepath.Join(home, "out", "site.zip"), "site/index.html", "site/.env")}
		}, false},
	}
	// A program KARMAX starts runs in its working folder, so a relative
	// path there is that folder's.
	cases = append(cases, struct {
		name  string
		make  func() any
		allow bool
	}{"a relative path to a program", func() any {
		put(t, "API_KEY=1", home, "rel", "deep", ".env")
		t.Chdir(home)
		return []string{"drive", "upload", "rel/deep/../deep/.env"}
	}, false}, struct {
		name  string
		make  func() any
		allow bool
	}{"an empty tokens.json", func() any { return map[string]any{"file": put(t, "", home, "conf", "token.json")} }, false})
	for _, c := range cases {
		in := c.make()
		err := CheckSent(in)
		if args, ok := in.([]string); ok {
			err = CheckFiles(args, false)
		}
		if c.allow && err != nil {
			t.Errorf("%s: refused, but it holds no secret: %v", c.name, err)
		}
		if !c.allow && !refusedErr(err) {
			t.Errorf("%s: passed: %v", c.name, err)
		}
	}
}
