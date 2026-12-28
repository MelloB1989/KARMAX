package config

import (
	"strings"
	"testing"
)

func TestWhereAChatsReposAreFetchedFrom(t *testing.T) {
	for _, x := range []struct {
		c    ChatFetch
		want string
	}{
		{ChatFetch{}, ""},
		{ChatFetch{URL: "https://git.example.com/acme/{repo}.git", TokenEnv: "GIT_TOKEN", Limit: "3gb", Floor: "500mb"}, ""},
		{ChatFetch{URL: "git@git.example.com:acme/{repo}.git"}, ""},
		{ChatFetch{URL: "ssh://git@git.example.com/acme/{repo}.git"}, ""},
		{ChatFetch{URL: "https://git.example.com/acme/web.git"}, "want {repo}"},
		{ChatFetch{URL: "https://{repo}.example.com/{repo}"}, "in its path"},
		{ChatFetch{URL: "https://made-up@git.example.com/{repo}"}, "credentials"},
		{ChatFetch{URL: "/srv/{repo}"}, "want ssh://"},
		{ChatFetch{URL: "git@git.example.com:acme/{repo}.git", TokenEnv: "GIT_TOKEN"}, "https:// url alone"},
		{ChatFetch{URL: "https://git.example.com/{repo}", TokenEnv: "GIT_TOKEN", TokenFile: "/t"}, "not both"},
		{ChatFetch{URL: "https://git.example.com/{repo}", TokenEnv: "a b"}, "variable's name"},
		{ChatFetch{URL: "https://git.example.com/{repo}", TokenFile: "t"}, "absolute path"},
		{ChatFetch{TokenEnv: "GIT_TOKEN"}, "without a url"},
		{ChatFetch{Floor: "much"}, "want a size"},
	} {
		err := x.c.validate()
		if (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want) {
			t.Errorf("%+v: %v, want %q", x.c, err, x.want)
		}
		if err != nil && strings.Contains(err.Error(), "made-up") {
			t.Errorf("it says what may be a token: %v", err)
		}
	}
	if c := (ChatFetch{Limit: "3gb"}); c.LimitBytes() != 3<<30 || c.FloorBytes() != 5<<30 {
		t.Errorf("%d %d", c.LimitBytes(), c.FloorBytes())
	}
}
