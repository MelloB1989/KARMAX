package custom

import (
	"slices"
	"strings"
	"testing"
)

const opening = `groups:
  developers:
    logins: [ada@example.com]
    allow: [{api: agents.chat, profiles: [help], repos: ["*"]}]
profiles:
  help:
    agents: [agent-07]
    repos: [web]
    more_repos:
      names: ["*", api]
      except: [infra, "secret-*"]
      about: {api: The interface}
`

func TestTheReposAChatMayOpen(t *testing.T) {
	c, err := Parse("customize.yaml", []byte(opening))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["help"]
	got := p.More([]string{"web", "docs", "Infra", "SECRET-keys", "infra", "..", ".git", "-x", "a b"})
	if !slices.Equal(got, []string{"api", "docs"}) {
		t.Errorf("%q", got)
	}
	if !strings.Contains(p.Explained(), "may open more repos: *, api except infra, secret-*") {
		t.Errorf("%q", p.Explained())
	}
	here := func(string) bool { return true }
	if warn, errs := c.Unknown([]string{"web", "infra", "secret-a"}, here, true); len(errs) != 0 || len(warn) != 1 || !strings.Contains(warn[0], "line 10: profiles.help: more_repos: 1 of the names are not in the code folder") {
		t.Errorf("%q %v", warn, errs)
	}
	warn, errs := c.Unknown([]string{"web", "infra"}, func(string) bool { return false }, false)
	if len(warn) != 0 || len(errs) != 3 {
		t.Fatalf("%q %v", warn, errs)
	}
	for i, want := range []string{`line 8: profiles.help: repos: there is no repo "web"`, `line 10: profiles.help: more_repos: there is no repo "api"`, `line 11: profiles.help: more_repos: except: there is no repo "secret-*"`} {
		if !strings.Contains(errs[i].Error(), want) {
			t.Errorf("%v, want %s", errs[i], want)
		}
	}
}

func TestWhatMoreReposRefuses(t *testing.T) {
	for old, x := range map[string][2]string{
		`names: ["*", api]`:            {`names: [../api]`, `"../api": want the plain name`},
		`names: ["*", api] `:           {``, "names is empty"},
		`names: ["*", api]  `:          {`names: [org/api]`, "want the plain name"},
		`names: ["*", api]   `:         {`names: ["api*"]`, "want the plain name"},
		`except: [infra, "secret-*"]`:  {`except: ["[a"]`, "no name or pattern"},
		`except: [infra, "secret-*"] `: {`except: []`, "except is empty"},
		`{api: The interface}`:         {`{api: "a\nb"}`, "one line"},
		`, repos: ["*"]`:               {``, "profile help has more_repos, so this entry needs repos"},
		"profiles:\n":                  {"repo_rights: nobody\nprofiles:\n", `repo_rights "nobody"`},
		"    repos: [web]\n":           {"    repos: [web]\n    commands: {open_repo: {about: x, run: [x]}}\n", "is the tool of more_repos"},
	} {
		text := strings.Replace(opening, strings.TrimRight(old, " "), x[0], 1)
		if strings.HasSuffix(old, "\n") {
			text = strings.Replace(opening, old, x[0], 1)
		}
		if text == opening {
			t.Fatalf("%q is not there", old)
		}
		if _, err := Parse("customize.yaml", []byte(text)); err == nil || !strings.Contains(err.Error(), x[1]) {
			t.Errorf("%q: %v, want %s", x[0], err, x[1])
		}
	}
	// A profile without more repos needs no list, and neither does an entry where an extension is asked.
	if _, err := Parse("customize.yaml", []byte(strings.Replace(opening[:strings.Index(opening, "    more_repos")], `, repos: ["*"]`, "", 1))); err != nil {
		t.Error(err)
	}
	if c, err := Parse("customize.yaml", []byte("extensions: {who: {}}\nrepo_rights: who\n"+strings.Replace(opening, `, repos: ["*"]`, "", 1))); err != nil {
		t.Error(err)
	} else if w := c.Warnings(); len(w) != 1 || !strings.Contains(w[0], "line 2: repo_rights: fleetd takes it") {
		t.Errorf("%q", w)
	}
}

// A chat's attached files lie in the folder files/, beside its repos: a repo of that name would replace them.
func TestNoRepoIsLaidOverTheAttachedFiles(t *testing.T) {
	p := Profile{MoreRepos: MoreRepos{Names: []string{"*", "files", "api"}}}
	if got := p.Written(); !slices.Equal(got, []string{"api"}) {
		t.Errorf("written: %v", got)
	}
	if p.opens("files") || !p.opens("api") {
		t.Error("the folder of the attached files is a repo's")
	}
	for _, x := range []struct{ old, new, want string }{
		{`names: ["*", api]`, `names: ["*", files]`, `line 10: profiles.help: more_repos: a repo called "files" cannot be in a chat`},
		{"repos: [web]", "repos: [web, files]", `line 8: profiles.help: repos: a repo called "files" cannot be in a chat`},
		{"repos: [web]", "repos: [files/web]", `line 8: profiles.help: repos: a repo called "files/web" cannot be in a chat`},
	} {
		text := strings.Replace(opening, x.old, x.new, 1)
		if _, err := Parse("customize.yaml", []byte(text)); text == opening || err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v, want %s", x.new, err, x.want)
		}
	}
	for _, name := range []string{"files-api", "web/files"} { // these lie elsewhere
		if _, err := Parse("customize.yaml", []byte(strings.Replace(opening, "repos: [web]", "repos: ["+name+"]", 1))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
