package custom

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, text string) (Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), File)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestLoad(t *testing.T) {
	c, err := load(t, "client: {name: Nyx}\ngroups:\n  builders:\n    logins: [friend@example.com]\n    access: [chat.view, chat.create]\n    dirs: [/srv/projects]\n    user: builder\n")
	if err != nil || c.Client.Name != "Nyx" || c.Groups["builders"].User != "builder" {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err := Load(filepath.Join(t.TempDir(), File)); err != nil || len(c.Groups) != 0 {
		t.Fatalf("an absent file: %+v %v", c, err)
	}
	if _, err := load(t, ""); err != nil {
		t.Fatalf("an empty file: %v", err)
	}
}

func TestLoadRefuses(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ownUser := "as_operator"
	if me.Username == "root" {
		ownUser = "plain OS user"
	}
	g := func(s string) string { return "groups:\n  g: {" + s + "}\n" }
	for text, want := range map[string]string{
		"cleint: {name: Nyx}":                                                             "cleint",
		"client: {name: \"a\\x1b[31m\"}":                                                  "client.name",
		"client: {name: ElevenChars}":                                                     "client.name",
		"groups:\n  admin: {logins: [a@b.c], access: [chat.view]}":                        "fleetd's own",
		g("access: [chat.view]"):                                                          "no logins",
		g("logins: ['*@example.com'], access: [chat.view]"):                               "no wildcard",
		g("logins: [a@example.com]"):                                                      "no access",
		g("logins: [a@example.com], access: [chat.everything]"):                           "want one of",
		g("logins: [a@example.com], access: [chat.create], user: u"):                      "needs dirs",
		g("logins: [a@example.com], access: [chat.send]"):                                 "any command",
		g("logins: [a@example.com], access: [chat.send], user: u, as_operator: true"):     "any command",
		g("logins: [a@example.com], access: [chat.create], user: u, dirs: [/srv/../etc]"): "clean absolute",
		g("logins: [a@example.com], access: [chat.send], user: '#0'"):                     "plain OS user",
		g("logins: [a@example.com], access: [chat.send], user: root"):                     "plain OS user",
		g("logins: [a@example.com], access: [chat.send], user: " + me.Username):           ownUser,
	} {
		if _, err := load(t, text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{"Nyx": "Nyx", " Ira ": "Ira", "\x1b[2JIra": "2JIra", "日本": "", "Abcdefghi jk": "Abcdefghi"} {
		if got := CleanName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
