package fsscope

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sendHome is a machine with nothing but what the test puts on it.
func sendHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WACLI_HOME", "")
	SetSendRules(SendRules{})
	t.Cleanup(func() { SetSendRules(SendRules{}) })
	return home
}

func put(t *testing.T, text string, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func try(path string) error {
	f, err := OpenToSend(path)
	if err == nil {
		f.Close()
	}
	return err
}

func TestOrdinaryFilesAreSent(t *testing.T) {
	home := sendHome(t)
	SetSendRules(SendRules{Open: []string{filepath.Join(home, ".karmax", "calls")}})
	for name, p := range map[string]string{
		"a document":              "Documents/report.pdf",
		"a worktree":              "work/wt/app.topic/out/report.html",
		"a project":               "code/app/dist/export.csv",
		"a session's file":        ".karmax/sessions/claude_code/report.xlsx",
		"a session's folder":      ".karmax/sessions/task-1/out/report.xlsx",
		"a session's worktree":    ".karmax/sessions/main/.claude/worktrees/x/report.pdf",
		"a received file":         ".wacli/media/15550100002_s.whatsapp.net/photo.jpg",
		"a recorded call":         ".wacli/calls/1/audio.wav",
		"a configured folder":     ".karmax/calls/2026/call.ogg",
		"secrets-policy.pdf":      "secrets-policy.pdf",
		"keynote.pdf":             "keynote.pdf",
		"token-usage.csv":         "token-usage.csv",
		"environment.md":          "environment.md",
		"a public key":            "id_rsa.pub",
		"a folder of that sort":   "secrets-policy/plan.txt",
		"a project's instruction": "code/app/CLAUDE.md",
	} {
		if err := try(put(t, "x", home, p)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	temp, err := os.CreateTemp("", "report-*.pdf")
	if err != nil {
		t.Fatal(err)
	}
	temp.Close()
	defer os.Remove(temp.Name())
	if err := try(temp.Name()); err != nil {
		t.Errorf("a temp folder: %v", err)
	}
	if err := try("~/Documents/report.pdf"); err != nil {
		t.Errorf("a path from ~: %v", err)
	}
	if err := try(put(t, "PK\x03\x04rest", home, "talk.key")); err != nil {
		t.Errorf("a Keynote file: %v", err)
	}
}

func TestSecretsAndKarmaxsOwnStateAreNeverSent(t *testing.T) {
	home := sendHome(t)
	data := filepath.Join(home, "state")
	SetSendRules(SendRules{DataDir: data, Open: []string{filepath.Join(data, "work"), home},
		Own: []string{filepath.Join(home, "db.sqlite")}, Never: []string{"~/Private"}})
	config := put(t, "x", home, "etc", "assistant.conf")
	put(t, config+"\n", data, "config-path")
	paths := []string{config}
	for _, p := range []string{
		".env", "app/.env.production", "app/prod.env", "app/.env.bak", ".ssh/config", ".aws/credentials",
		".gnupg/x", ".config/gcloud/a.db", "app/secrets/plan.txt", "App/Secrets/plan.txt", "server.pem", "tls.key",
		"id_ed25519", "backup/id_rsa.old", ".netrc", "client_secret_1.json", "token.json", "karmax.yaml",
		".karmax/karmax.log", ".karmax/db/karmax.db", ".karmax/memory/a.md", ".wacli/session.db",
		".karmax/sessions/main/CLAUDE.md", ".karmax/sessions/main/.claude/x", ".karmax/sessions/.skills/x.md",
		"state/karmax.log", "state/memory/a.md", "state/work/x/.mcp.json", "db.sqlite", "Private/diary.txt",
	} {
		// files-rest-2: an ambiguous name is judged by what the file holds.
		text := "x"
		switch filepath.Base(p) {
		case "plan.txt", "token.json":
			text = "github ghp_Xq8rT2vLm9KpZw4NbY7cHd3JfS6gUa1eRo0i"
		case "server.pem":
			text = "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n"
		}
		paths = append(paths, put(t, text, home, p))
	}
	link, dir := filepath.Join(home, "holiday.jpg"), filepath.Join(home, "album")
	if err := errors.Join(os.Symlink(filepath.Join(home, ".env"), link), os.Symlink(filepath.Join(home, ".ssh"), dir)); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(paths, link, dir+"/config", home+"/app/../.ssh/config") {
		err := try(p)
		if !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), "because") ||
			!strings.Contains(err.Error(), "operator, who can send it themselves") {
			t.Errorf("the refusal does not say which, why and what now: %v", err)
		}
	}
	if err := try(put(t, "x", data, "work", "x", "report.pdf")); err != nil {
		t.Errorf("a made file: %v", err)
	}
}

func TestFilesNamedInAToolsInputAreChecked(t *testing.T) {
	home := sendHome(t)
	report, secret := put(t, "x", home, "report.pdf"), put(t, "x", home, ".env")
	list := func(name, path string) string {
		return put(t, `{"to":"1","text":"a"}`+"\n"+`{"to":"2","media_path":"`+path+`"}`, home, name)
	}
	spec := func(name, path string) string { return put(t, "to=1,text=a, b\nto=2,media="+path, home, name) }
	for name, in := range map[string]func(p string) any{
		"flag":       func(p string) any { return []string{"send", "--media", p} },
		"flag=":      func(p string) any { return []string{"send", "--media=" + p} },
		"short flag": func(p string) any { return []string{"send", "-f" + p} },
		"positional": func(p string) any { return []string{"upload", p} },
		"list":       func(p string) any { return []string{"--attach", report + "," + p} },
		"item":       func(p string) any { return []string{"--item", "to=1, media=" + p} },
		"json":       func(p string) any { return []string{"api", "POST", "/send", `{"media_path":"` + p + `"}`} },
		"@":          func(p string) any { return []string{"--data", "@" + p} },
		"nested": func(p string) any {
			return map[string]any{"items": []any{map[string]any{"to": "1", "Media": p}}}
		},
		"items-file":      func(p string) any { return []string{"bulk-send", "--items-file", p} },
		"body-file":       func(p string) any { return []string{"api", "--body-file=" + p, "POST", "/send"} },
		"media in a file": func(p string) any { return []string{"--items-file", list("l"+filepath.Base(p), p)} },
		"media in a spec": func(p string) any { return []string{"--items-file", spec("s"+filepath.Base(p), p)} },
	} {
		if err := CheckFiles(in(secret), true); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: a secret: %v", name, err)
		}
		if err := CheckFiles(in(report), true); err != nil {
			t.Errorf("%s: an ordinary file: %v", name, err)
		}
	}
	for _, in := range []any{
		[]string{"send", "--text", secret}, map[string]any{"text": "a, b=c", "n": 1.5, "media": ""},
	} {
		if err := CheckFiles(in, true); err != nil {
			t.Errorf("words are no file: %v: %v", in, err)
		}
	}
	if err := CheckFiles(map[string]any{"media": ".env"}, true); err == nil {
		t.Error("a path from the daemon's own folder was let through")
	}
}
