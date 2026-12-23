package runtime

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/agent"
)

func TestARequestTitleIsThePersonsWords(t *testing.T) {
	prompt := "Who is speaking (authoritative: decided from the account):\n- Your operator is Ram.\nAnswer the latest message."
	cases := []struct {
		name, asked, loop, want string
	}{
		{"their words", "make the onboarding deck", "chat-watch", "make the onboarding deck"},
		{"one line", "  make the deck\n\n for   Northwind ", "", "make the deck for Northwind"},
		{"no words from a workflow", "", "chat-watch", "Work for the chat-watch workflow"},
	}
	for _, c := range cases {
		req := agent.NewRequest("r", agent.RequestAsk)
		req.Asked, req.Text, req.Loop = c.asked, prompt, c.loop
		if got := requestTitle(req); got != c.want {
			t.Errorf("%s: title = %q, want %q", c.name, got, c.want)
		}
	}

	// The app's own requests have only a text, and it is what was typed.
	req := agent.NewRequest("r", agent.RequestChat)
	req.Text = "check the build\nplease"
	if got := requestTitle(req); got != "check the build please" {
		t.Errorf("title = %q", got)
	}
}

func TestALongTitleIsCutBetweenCharacters(t *testing.T) {
	req := agent.NewRequest("r", agent.RequestMessage)
	req.Asked = strings.Repeat("é", 400)
	got := requestTitle(req)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) > maxTitle+1 {
		t.Errorf("title = %q", got)
	}
}

func TestATitleHoldsNoSecret(t *testing.T) {
	key := "sk-" + strings.Repeat("a1B2", 10)
	cases := map[string][]string{
		"deploy it, the password is hunter22":        {"hunter22"},
		"use api_key=abcd1234efgh for the call":      {"abcd1234efgh"},
		"password: hunter22 then log in":             {"hunter22"},
		"my otp 482913 for the bank":                 {"482913"},
		"try " + key + " with the new model":         {key[:12]},
		"curl with Authorization: Bearer abc.def.gh": {"abc.def.gh"},
		"clone https://ram:hunter22@example.com/r":   {"hunter22"},
		// Cut at the limit, half a key would no longer look like one.
		strings.Repeat("x ", 55) + key: {"sk-a1B2"},
	}
	for asked, secrets := range cases {
		req := agent.NewRequest("r", agent.RequestMessage)
		req.Asked = asked
		got := requestTitle(req)
		for _, s := range secrets {
			if strings.Contains(got, s) {
				t.Errorf("title of %q still holds %q: %q", asked, s, got)
			}
		}
	}
	for _, plain := range []string{"reset the password page", "rotate the api key for staging", "why is the token count high"} {
		req := agent.NewRequest("r", agent.RequestMessage)
		req.Asked = plain
		if got := requestTitle(req); got != plain {
			t.Errorf("title of %q was changed to %q", plain, got)
		}
	}
}
