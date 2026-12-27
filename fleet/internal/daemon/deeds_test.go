package daemon

import (
	"encoding/json"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func TestACallInPlainWords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ tool, args, want string }{
		{"google.mail.send", `{"to":"x@example.com","subject":"The invoice"}`, "send an email"},
		{"comms.send", `{"channel_id":"whatsapp-main","target":"Block B"}`, "send a WhatsApp message"},
		{"comms.send", `{"target":"Block B","text":"hello"}`, "send a message"},
		{"comms.send", `{"channel_id":7}`, "send a message"},
		{"github.comment@work", `{"repo":"example/app"}`, "comment on GitHub"},
		{"github.review", `{"event":"APPROVE"}`, "approve a pull request on GitHub"},
		{"github.review", `{"event":"REQUEST_CHANGES"}`, "ask for changes to a pull request on GitHub"},
		{"github.review", `{"event":["x"]}`, "review a pull request on GitHub"},
		{"github.merge", `not json`, "merge a pull request on GitHub"},
		{"google.drive.delete", `{}`, "call google.drive.delete"},
		{"x.y@work", ``, "call x.y@work"},
	} {
		a := ledger.Approval{Kind: ledger.ApprovalKarmax, Agent: "agent-02", Tool: c.tool}
		if got, _ := approvalWords(a, json.RawMessage(c.args)); got != "agent-02 wants to "+c.want {
			t.Errorf("%s %s: %q, want %q", c.tool, c.args, got, c.want)
		}
	}
}
