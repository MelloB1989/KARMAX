package opsask

import (
	"strings"
	"testing"
)

// What people write, and what may be made of it. want is the choice recorded,
// with its comment after a "|"; "" is nothing recorded.
func TestReadChoice(t *testing.T) {
	review := []Choice{{ID: "approve", Label: "Approve"}, {ID: "reject", Label: "Reject", NeedsReason: true}}
	uat := []Choice{{ID: "pass", Label: "Pass"}, {ID: "fail", Label: "Fail", NeedsReason: true}}
	changes := []Choice{{ID: "approve", Label: "Approve"}, {ID: "approve_with_changes", Label: "Approve with changes"}, {ID: "changes", Label: "Ask for changes"}}
	override := []Choice{{ID: "override", Label: "Override", NeedsReason: true}, {ID: "sign_off", Label: "Sign off (final)"}, {ID: "deploy", Label: "Deploy"}}
	colour := []Choice{{ID: "blue", Label: "Blue"}, {ID: "green", Label: "Dark green"}}
	for _, c := range []struct {
		choices    []Choice
		text, want string
	}{
		// alone
		{review, "A7K2 approve", "approve"},
		{review, "Approve A7K2", "approve"},
		{review, "a7k2 APPROVED!", "approve"},
		{review, "  \"A7K2 Approve\"  ", ""},
		{review, "A7K2: approve.", "approve"},
		{review, "A7K2\napprove", "approve"},
		{review, "yes A7K2", "approve"},
		{review, "ok, A7K2", "approve"},
		{review, "A7K2 👍", "approve"},
		{review, "*approve* A7K2", ""},
		{review, "approve", "approve"},
		{review, "A7K2 no", "reject"},
		{review, "no A7K2", "reject"},
		{review, "Reject A7K2", "reject"},
		{review, "A7K2 👎", "reject"},
		{uat, "ok A7K2", "pass"},
		{uat, "A7K2 passed", "pass"},
		{uat, "A7K2 no", "fail"},
		{uat, "FAIL A7K2", "fail"},
		{changes, "approve with changes A7K2", "approve_with_changes"},
		{changes, "A7K2 approve, with changes", "approve_with_changes"},
		{changes, "A7K2 ask for changes", "changes"},
		{colour, "A7K2 dark green", "green"},
		// with a comment
		{review, "A7K2 approve: looks good", ""},
		{review, "approve A7K2, thanks for the quick fix", ""},
		{review, "A7K2 approve - nice work", ""},
		{review, "A7K2 approve\nThank you all", ""},
		{review, "yes A7K2 — ship it", ""},
		{review, "approve: well done A7K2", ""},
		{review, "A7K2 reject: too early", "reject|too early"},
		{review, "reject A7K2 too early", "reject|too early"},
		{review, "reject A7K2: why now? do not approve this, wait", "reject|why now? do not approve this, wait"},
		{review, "A7K2 rejected, the title is wrong", "reject|the title is wrong"},
		{uat, "Fail A7K2: login does not work\nand no logout", "fail|login does not work\nand no logout"},
		{changes, "A7K2 ask for changes: not the title, the body", "changes|not the title, the body"},
		{colour, "A7K2 blue, like the sky", "blue|like the sky"},
		{uat, "fail A7K2: ok on mobile, broken on desktop", "fail|ok on mobile, broken on desktop"},
		{review, "Approve A7K2.", "approve"},
		{review, "A7K2 approve!! 👍🏽", "approve"},
		{review, "👍🏽 A7K2", "approve"},
		{review, "✅\uFE0F A7K2", "approve"},
		{override, "sign off (final) A7K2", "sign_off"},
		{override, "Sign off A7K2", "sign_off"},
		{override, "A7K2 deploy", "deploy"},
		{override, "A7K2 deploy: to staging", ""},
		{override, "Override A7K2: the customer waits", ""},
		// more words than the yes
		{review, "ok, let me check", ""},
		{review, "ok, I'll look at it tonight", ""},
		{review, "ok, looking", ""},
		{review, "yes, provided the tests pass", ""},
		{review, "yes, as long as the backup is there", ""},
		{review, "yes, assuming Bob agrees", ""},
		{review, "ok, give me an hour", ""},
		{review, "ok, what is this", ""},
		{review, "ok, need more info", ""},
		{review, "yes, I disagree", ""},
		{review, "ok, who are you", ""},
		{review, "yes, pending review", ""},
		{review, "ok, on monday", ""},
		{review, "ok: hmm", ""},
		{review, "yes, minus the backups", ""},
		{review, "yes, I saw this", ""},
		{review, "ok, will answer soon", ""},
		{review, "ok, checking with Bob", ""},
		{review, "yes, subject to legal", ""},
		{review, "ok, send me the details", ""},
		{review, "ok\nlet me see", ""},
		{review, "y, u ask", ""},
		{review, "ok, chustanu", ""},
		{review, "ok, dekhta hoon", ""},
		{review, "yes, joking", ""},
		{review, "ok, got it", ""},
		{review, "ok, let me check A7K2", ""},
		{review, "A7K2 ok, let me check", ""},
		// a decision nobody made
		{review, "A7K2 ok but not today", ""},
		{review, "A7K2 yes? what is this", ""},
		{review, "A7K2 approve?", ""},
		{review, "A7K2 approve not", ""},
		{review, "A7K2 yes no", ""},
		{review, "A7K2 approve\nreject", ""},
		{review, "A7K2 reject\napprove", ""},
		{review, "A7K2 approve, not", ""},
		{review, "not approve A7K2", ""},
		{review, "do not approve A7K2", ""},
		{review, "A7K2 don't approve", ""},
		{review, "is it safe to approve A7K2 now?", ""},
		{review, "A7K2 approve, except the last commit", ""},
		{review, "A7K2 ok, later", ""},
		{review, "A7K2 ok, wait", ""},
		{review, "A7K2 approve, but don’t merge", ""},
		{review, "A7K2 approve, once tests pass", ""},
		{review, "A7K2 yes, I'd reject it otherwise", ""},
		{review, "A7K2 approve looks good", ""},
		{review, "A7K2 yes-ish", ""},
		{review, "A7K2 yes...", ""},
		{review, "A7K2 ok… hmm", ""},
		{review, "A7K2 ~approve~", ""},
		{review, "A7K2 approve: really?", ""},
		{review, "A7K2 approve 👎", ""},
		{review, "A7K2 no, all good", ""},
		{review, "no problem A7K2", ""},
		{review, "A7K2 reject?", ""},
		{review, "A7K2 looks good", ""},
		{review, "A7K2 yesterday", ""},
		{review, "A7K2", ""},
		{review, "A7K2 haan theek hai", ""},
		{review, "A7K2 ok, abhi nahi", ""},
		{review, "A7K2 yes, mat karo", ""},
		{review, "A7K2 ok, lekin kal", ""},
		{review, "A7K2 ok, vaddu", ""},
		{review, "A7K2 yes, kani repu", ""},
		{uat, "A7K2 pass, but the footer is broken", ""},
		{uat, "A7K2 pass: except on mobile", ""},
		{uat, "A7K2 pass/fail", ""},
		{uat, "A7K2 passes on my machine", ""},
		{changes, "A7K2 approve, but with changes", ""},
		{colour, "A7K2 blue or green", ""},
		{colour, "A7K2 blue, green", ""},
	} {
		got := ""
		if ch, comment, v := readChoice(c.choices, "A7K2", c.text, c.choices[0].ID == "blue"); v == taken {
			got = strings.TrimSuffix(ch.ID+"|"+comment, "|")
		}
		if got != c.want {
			t.Errorf("%q = %q, want %q", c.text, got, c.want)
		}
	}
}
