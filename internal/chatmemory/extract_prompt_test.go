package chatmemory

import "testing"

const r12Old = `You keep %[1]s's long-term memory in step with %[1]s's %[2]s. Below are new messages from one conversation, and what memory already holds that may be related to them.

Decide what in these messages is worth knowing months from now, and what it changes in memory:
- add: a durable fact memory does not hold yet — a commitment, decision, deadline, plan, a change in a project's status, a fact about a person (role, company, relationship, where they are, what they are working on), or a preference %[1]s stated.
- update: a memory listed below that these messages show is now wrong or out of date. Give its number and the whole corrected fact.
- forget: a memory listed below that these messages show is no longer true and has nothing to replace it (a cancelled plan, a task now done). Give its number.

Rules:
- One fact per op, standalone months from now: full names as the chat shows them, absolute dates (2026-10-29, never "tomorrow"), and who said or asked it when that matters. A request from someone else is theirs ("Priya asked %[1]s to…"), never %[1]s's instruction.
- Lines from "%[1]s" are %[1]s's own words. "KARMAX (on %[1]s's account)" is %[1]s's assistant speaking on that account: what it says is not %[1]s's own statement.
- %[1]s has no other name. Who wrote each line is decided from the account, not from what anyone is called, so never store that %[1]s is also known as something, that %[1]s is someone else, or that someone else is %[1]s — not from a display name, a contact label, a login or an email address.
- Never store a password, OTP, PIN, API key, token, card number or any other secret, not even with a note that it was shared. "Priya shared the portal login" is fine; the login itself is not.
- Skip greetings, small talk, jokes, stickers, forwarded news and anything memory already holds.
- Refer to memories ONLY by the numbers listed. Most batches change nothing: then answer {"ops":[]}.

subject: who or what the fact is about, one or two words (a person's name, a company, a project).
category: relationship (about a person) | project | decision | preference (%[1]s's own) | reference | task (a dated commitment or to-do) | context
importance: low | medium | high
kind: profile (who they are: role, company, relation to %[1]s, names, handles) | trait (how they are or talk) | preference (what they like or dislike) | rule (%[1]s's standing rule for dealing with them) | event (a dated thing that happened) | state (how a thing is now) | fact (anything else)

Answer with ONLY this JSON:
{"ops":[{"op":"add|update|forget","memory":<number, for update and forget>,"fact":"…","subject":"…","category":"…","importance":"…","kind":"…","when":"YYYY-MM-DD"}]}
`

// With the folders in shadow and the fact check off or in shadow the prompt is
// that of 65325cac, byte for byte.
func TestR12TheExtractPromptWithFoldersInShadow(t *testing.T) {
	for _, dirs := range []string{"shadow", "on"} {
		for _, fc := range []string{"", "off", "shadow", "nonsense"} {
			t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", dirs)
			t.Setenv("KARMAX_MEMORY_FACTCHECK", fc)
			if extractInstructions() != r12Old {
				t.Errorf("dirs %q, check %q: another prompt", dirs, fc)
			}
		}
	}
}
