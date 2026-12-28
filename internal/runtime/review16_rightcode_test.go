package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// review16Says is a turn over said with approvals open, whose model approves
// each that still waits; it returns what the operator is told.
func review16Says(c *chatOf, said string, ps ...store.StoredProposal) string {
	var told strings.Builder
	tool := &proposalDecideTool{store: c.db, msg: said10(said, time.Now()),
		refused: func(p store.StoredProposal, _, why string) error {
			told.WriteString(p.ID + ": " + why + "\n")
			return nil
		},
		decide: func(p store.StoredProposal, decision, note, by string) error {
			if decision == "approve" {
				_, err := c.db.AgreeProposal(p, "", note, by)
				return err
			}
			return c.db.DecideProposalBy(p.ID, "rejected", note, by)
		}}
	tool.first(context.Background())
	for _, p := range ps {
		if c.status(p) == "pending" {
			if _, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": "approve"}); err != nil {
				c.Fatal(err)
			}
		}
	}
	return told.String()
}

// The right code with a plain yes approves, also beside the phrases of the
// grammar that have an "it" in them.
func TestReview16TheRightCodeWithAPlainYesApproves(t *testing.T) {
	for _, form := range []string{
		"yes %", "ok % please", "% yes", "%. yes", "yes, %!", "yes\n%", "Reply: yes %", "👍 %", "go ahead %", "approve it %", "send it %", // these hold
		"do it %", "yes %, do it", "go for it %",
	} {
		for _, small := range []bool{false, true} {
			c := newChat(t)
			p := c.pending("p1", "delete the old bucket", time.Hour)
			code := shownCode(c, p)
			if small {
				code = strings.ToLower(code)
			}
			told := review16Says(c, strings.Replace(form, "%", code, 1), p)
			if got := c.status(p); got != "approved" {
				t.Errorf("%q, small %v: %s, told %q", form, small, got, told)
			}
		}
	}
}

// One message answers one approval. A yes to two is no condition on the first
// one, so it rejects neither, and nobody is told that a right code is wrong.
func TestReview16AYesToTwoRejectsNeither(t *testing.T) {
	for _, form := range []string{"yes % @", "yes %, yes @", "yes %\nyes @", "yes % and @"} {
		c := newChat(t)
		p, q := c.pending("p1", "delete the old bucket", time.Hour), c.pending("p2", "delete the new bucket", time.Hour)
		said := strings.NewReplacer("%", shownCode(c, p), "@", shownCode(c, q)).Replace(form)
		told := review16Says(c, said, p, q)
		for _, x := range []store.StoredProposal{p, q} {
			if c.status(x) == "rejected" {
				t.Errorf("%q: %s is rejected", form, x.ID)
			}
		}
		if strings.Contains(told, codeAnswer(codeWrong).Error()) {
			t.Errorf("%q: told %q", form, told)
		}
	}
}
