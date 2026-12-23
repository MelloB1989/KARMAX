package tailnet

import (
	"reflect"
	"testing"
)

func TestParseLocalProfiles(t *testing.T) {
	const list = `[{"ID":"a1a1","Name":"alice@example.com","NetworkProfile":{"MagicDNSName":"tail-a.ts.net","DomainName":"example-a.ts.net","DisplayName":""},"UserProfile":{"LoginName":"alice@example.com"}},
{"ID":"c3c3","Name":"carol@example.com","NetworkProfile":{"MagicDNSName":"tail-c.ts.net.","DomainName":"org.example.com","DisplayName":"Example Org"}}]`
	a := Profile{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Domain: "example-a.ts.net", MagicDNS: "tail-a.ts.net"}
	c := Profile{ID: "c3c3", Tailnet: "Example Org", Account: "carol@example.com", Domain: "org.example.com", MagicDNS: "tail-c.ts.net", Current: true}
	for _, tc := range []struct {
		name, list, cur string
		want            []Profile
		bad             bool
	}{
		{"two, the second in use", list, `{"ID":"c3c3"}`, []Profile{a, c}, false},
		{"none, and a new empty one in use", `[]`, `{"ID":""}`, []Profile{}, false},
		{"null", `null`, `{}`, []Profile{}, false},
		{"not profiles", `{"BackendState":"Running"}`, `{}`, nil, true},
		{"no current", list, `denied`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseLocalProfiles([]byte(tc.list), []byte(tc.cur))
			if (err != nil) != tc.bad || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestAProfileIsOnItsTailnetByAnyName(t *testing.T) {
	api := Profile{Tailnet: "Example Org", Account: "carol@example.com", Domain: "org.example.com", MagicDNS: "tail-c.ts.net"}
	cli := Profile{Tailnet: "Carol's", Account: "carol@example.com"}
	for _, c := range []struct {
		p    Profile
		tn   string
		want bool
	}{
		{api, "ORG.example.com", true}, {api, "tail-c.ts.net", true}, {api, "Example Org", true},
		{api, "carol@example.com", false}, // it says its own names: the login is not one
		{cli, "carol@example.com", true}, {cli, "org.example.com", false}, {Profile{}, "", false},
	} {
		if got := c.p.On(c.tn); got != c.want {
			t.Errorf("%+v on %q: %v", c.p, c.tn, got)
		}
	}
}
