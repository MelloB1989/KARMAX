package fsscope

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func put(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func try(ctx context.Context, path string) error {
	f, _, err := OpenToSend(ctx, path)
	if err == nil {
		f.Close()
	}
	return err
}

func TestTheOperatorsOrdinaryFilesAreSent(t *testing.T) {
	home := sendHome(t)
	for _, p := range []string{
		"Documents/report.pdf", "Pictures/me.png", "code/app/main.go", "token-usage.csv", "monkey.txt",
		"environment.md", "Secrets of baking.pdf", ".config/app/theme.css", "id_rsa.pub",
		".karmax/sessions/claude_code/report.xlsx", ".wacli/media/1555_s.whatsapp.net/photo.jpg",
	} {
		if err := try(t.Context(), put(t, home, p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if err := try(t.Context(), "~/Documents/report.pdf"); err != nil {
		t.Errorf("a path from ~: %v", err)
	}
	slides := put(t, home, "talk.key")
	if err := os.WriteFile(slides, []byte("PK\x03\x04rest"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := try(t.Context(), slides); err != nil {
		t.Errorf("a Keynote file: %v", err)
	}
}

func TestSecretsAndKarmaxsOwnStateAreSentToNobody(t *testing.T) {
	home := sendHome(t)
	data := filepath.Join(home, "state")
	SetSendRules(SendRules{DataDir: data, Generated: filepath.Join(data, "work"),
		Own: []string{filepath.Join(home, "db.sqlite")}, Never: []string{"~/Private"}})
	config := put(t, home, "etc", "assistant.conf")
	put(t, data, "config-path")
	if err := os.WriteFile(filepath.Join(data, "config-path"), []byte(config+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{config}
	for _, p := range []string{
		".env", "app/.env.production", "app/prod.env", "app/.env.bak", ".ssh/config", ".aws/credentials",
		".gnupg/x", ".config/gcloud/a.db", "app/secrets/plan.txt", "App/Secrets/plan.txt", "server.pem", "tls.key",
		"id_ed25519", "backup/id_rsa.old", ".netrc", "client_secret_1.json", "token.json", "karmax.yaml",
		".karmax/karmax.log", ".karmax/db/karmax.db", ".wacli/session.db", ".karmax/sessions/main/CLAUDE.md",
		".karmax/sessions/.skills/x.md", "state/karmax.log", "state/memory/a.md", "state/work/x/.mcp.json",
		"db.sqlite", "Private/diary.txt",
	} {
		paths = append(paths, put(t, home, p))
	}
	for _, p := range paths {
		if err := try(t.Context(), p); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if err := try(t.Context(), put(t, data, "work", "x", "report.pdf")); err != nil {
		t.Errorf("a made file: %v", err)
	}

	// By another name for the same file.
	link := filepath.Join(home, "holiday.jpg")
	if err := os.Symlink(filepath.Join(home, ".env"), link); err != nil {
		t.Skip(err)
	}
	dir := filepath.Join(home, "album")
	if err := os.Symlink(filepath.Join(home, ".ssh"), dir); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{link, dir + "/config", home + "/Documents/../.ssh/config"} {
		_ = os.MkdirAll(filepath.Join(home, "Documents"), 0o755)
		if err := try(t.Context(), p); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// A sessions folder set to a wide place does not open what is inside it.
func TestAWideSessionsFolderOpensNothing(t *testing.T) {
	home := sendHome(t)
	SetSendRules(SendRules{Generated: home})
	if err := try(t.Context(), put(t, home, ".karmax", "memory", "a.md")); !errors.Is(err, ErrRefused) {
		t.Error(err)
	}
}

func TestSomebodyElsesTurnSendsOnlyItsOwnFiles(t *testing.T) {
	home := sendHome(t)
	report := put(t, home, "Documents", "report.pdf")
	old := put(t, home, ".karmax", "sessions", "claude_code", "old.pdf")
	if err := os.Chtimes(old, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	theirs := put(t, home, ".wacli", "media", "15550100002_s.whatsapp.net", "photo.jpg")
	others := put(t, home, ".wacli", "media", "15550100003_s.whatsapp.net", "photo.jpg")

	ctx := WithOther(t.Context(), "15550100002@s.whatsapp.net", time.Now())
	fresh := put(t, home, ".karmax", "sessions", "claude_code", "new.pdf")
	written := put(t, home, "out", "note.txt")
	Made(ctx, written)
	secret := put(t, home, ".env")
	Made(ctx, secret)

	for _, p := range []string{theirs, fresh, written} {
		if err := try(ctx, p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{report, old, others, secret} {
		if err := try(ctx, p); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", p, err)
		}
		if p != secret {
			if err := try(t.Context(), p); err != nil {
				t.Errorf("%s for the operator: %v", p, err)
			}
		}
	}
	if err := try(SameTurn(context.Background(), ctx), report); !errors.Is(err, ErrRefused) {
		t.Errorf("detached work: %v", err)
	}
	if err := try(WithOther(t.Context(), "..", time.Now()), others); !errors.Is(err, ErrRefused) {
		t.Errorf("a chat named ..: %v", err)
	}
}

func TestACopyIsWhatIsHandedOverAndItIsRemoved(t *testing.T) {
	home := sendHome(t)
	var o Outgoing
	path, err := o.Add(t.Context(), put(t, home, "report.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "x" || filepath.Base(path) != "report.pdf" {
		t.Errorf("%s holds %q", path, raw)
	}
	o.Close()
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Error("the copy was left behind")
	}
}
