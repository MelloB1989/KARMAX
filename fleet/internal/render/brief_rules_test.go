package render

import (
	"strings"
	"testing"
)

// The agent brief's critical rules: a tightening edit must not drop one. Each row's phrases are stable key
// phrases (whitespace folded), all of which must be present.
func TestAgentBriefKeepsItsCriticalRules(t *testing.T) {
	c := cfg(t)
	b, err := Brief(c, c.AgentNames()[0])
	if err != nil {
		t.Fatal(err)
	}
	b = strings.Join(strings.Fields(b), " ")
	for _, tc := range []struct {
		rule    string
		phrases []string
	}{
		{"secrets: `secret exec` is the only way to a value", []string{"`secret exec` is the only way to a value", "fleetctl secret exec"}},
		{"secrets: never write a value to a file or print it", []string{"never write one to a file or print it"}},
		{"no AskUserQuestion or plan mode", []string{"Never use AskUserQuestion or plan mode"}},
		{"questions go through fleetctl ask/tell/block", []string{"`fleetctl ask", "--kind question", "fleetctl block --on"}},
		{"report format fields", []string{"branch: fleet/<you>/<topic> @ <short sha>, pushed", "did: <path>", "tests: `<exact command>`",
			"undone: <list> | none", "seen, not touched: <list> | none", "needs: <change in a file you don't own> | none", "done"}},
		{"fleet formats win over caveman/cavecrew", []string{"report, question and review-findings formats win over caveman's or cavecrew's own"}},
		{"terminal text, the last message included, is megacave", []string{"the last message of a turn is terminal text too: write all of it in megacave (文言", "Never sum up there a report you already sent"}},
		{"messages and persisted text are in English", []string{"English is only for what leaves the session: `fleetctl tell`, `ask`, `block`, reports and findings, and what you write to files (code, comments, docs), commits and PRs"}},
		{"a harness reminder is answered through fleetctl", []string{"A harness reminder to keep the user updated is answered with `fleetctl tell`, or not at all"}},
		{"nothing after done; stop at once after a park", []string{"Nothing after `done`", "After `fleetctl block --park`, stop at once: no more commits, no merging another agent's branch into yours, no report"}},
		{"never merge or suggest merging another agent's unmerged branch", []string{"Never merge another agent's unmerged branch into yours, and never suggest it"}},
		{"never run git gc", []string{"Never run `git gc`"}},
		{"scope: do only what the brief says", []string{"**Scope.** Do what the brief says", "No drive-by refactors"}},
	} {
		for _, p := range tc.phrases {
			if !strings.Contains(b, p) {
				t.Errorf("rule dropped from the agent brief: %s (missing %q)", tc.rule, p)
			}
		}
	}
}
