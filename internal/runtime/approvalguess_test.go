package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/store"
)

// wrongOnes are n codes like code that are not it: each has a digit and a
// letter, as a code has. "22744" for "Q2744" is a number and no wrong code.
func wrongOnes(code string, n int) (out []string) {
	for i := range code {
		for _, l := range codeLetters {
			w := code[:i] + string(l) + code[i+1:]
			if w != code && hasDigitAndLetter(w) && !slices.Contains(out, w) {
				if out = append(out, w); len(out) == n {
					return out
				}
			}
		}
	}
	panic("too few")
}

func wrongSoFar(id string) int {
	approvalCodes.mu.Lock()
	defer approvalCodes.mu.Unlock()
	if g := approvalCodes.by[id]; g != nil {
		return g.wrong
	}
	return -1
}

// A wrong code counts in every way of writing in which the right one is read.
func TestAWrongCodeCountsHoweverItIsWritten(t *testing.T) {
	for name, write := range map[string]func(string) string{
		"in one word":     func(s string) string { return s },
		"in small":        strings.ToLower,
		"in two pieces":   func(s string) string { return s[:2] + " " + s[2:] },
		"small pieces":    func(s string) string { return strings.ToLower(s[:3] + " " + s[3:]) },
		"piece after yes": func(s string) string { return s[:1] + " " + s[1:] },
		"letter by letter": func(s string) string {
			return strings.Join(strings.Split(s, ""), " ")
		},
		"with dashes": func(s string) string { return strings.Join(strings.Split(s, ""), "-") },
		"struck out":  func(s string) string { return strings.Join(strings.Split(s, ""), "\u0336") },
		"look-alikes": strings.NewReplacer("A", "А", "B", "В", "E", "Е", "K", "К", "M", "М", "H", "Н", "P", "Р", "C", "С", "T", "Т", "X", "Х").Replace,
	} {
		t.Run(name, func(t *testing.T) {
			c := newChat(t)
			p := c.pending("p1", "delete the old bucket", time.Hour)
			code := shownCode(c, p)
			for i, wrong := range wrongOnes(code, wrongCodesMost) {
				if i > 0 && wrongSoFar(p.ID) != i {
					t.Fatalf("%d wrong codes count as %d", i, wrongSoFar(p.ID))
				}
				if ok, _ := c.says(p, "yes "+write(wrong)); ok {
					t.Fatal("a wrong code approved it")
				}
			}
			if ok, _ := c.says(p, "yes "+write(code)); ok {
				t.Error("the right code approves after five wrong ones")
			}
			fresh := approvalCodes.given(p.ID)
			if fresh == "" || fresh == code {
				t.Fatal("no new code was given")
			}
			if ok, told := c.says(p, "yes "+write(fresh)); !ok {
				t.Errorf("the new code does not approve: %s", told)
			}
		})
	}
}

// Many codes in one message are as many tries, and the right one among them
// is not told apart.
func TestManyCodesInOneMessageAreManyTries(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(c, p)
	wrong := wrongOnes(code, wrongCodesMost)
	if _, told := c.says(p, "yes "+strings.Join(append(wrong, code), " ")); !strings.Contains(told, "too many wrong codes") {
		t.Errorf("told %q", told)
	}
	if ok, _ := c.says(p, "yes "+code); ok {
		t.Error("the code still approves")
	}
}

// The right code, in pieces and beside words of an answer, is no wrong one.
func TestTheRightCodeIsNoWrongOne(t *testing.T) {
	for _, own := range []string{"yes K7QMX", "yes K7 QMX", "yes k7 qmx ji", "Reply: yes K-7-Q-M-X thanks", "no K7 QMX"} {
		if n := wrongCodes(own, map[string]bool{"k7qmx": true}); n != 0 {
			t.Errorf("%q counts %d wrong codes", own, n)
		}
	}
	for own, want := range map[string]int{"yes": 0, "yes TRULY": 0, "yes 23456": 0, "ok great, thanks": 0, "yes k7 qmy": 1, "yes K7QMY": 1, "yes YES K8": 1, "yes 2ABCD 3ABCD": 2} {
		if n := wrongCodes(own, map[string]bool{"k7qmx": true}); n != want {
			t.Errorf("%q counts %d wrong codes, want %d", own, n, want)
		}
	}
}

// The message itself counts, once, though no model takes it for an answer; talk
// of something else, and what nobody vouches for, does not.
func TestAWrongCodeCountsWithoutTheModel(t *testing.T) {
	for name, tc := range map[string]struct {
		said     string
		unproven string
		kind     string
		proven   func() error
		want     int
	}{
		"one word":                    {said: "yes WRONG", want: 1},
		"alone":                       {said: "WRONG", want: 1},
		"in pieces":                   {said: "yes WR ONG", want: 1},
		"a time in a talk":            {said: "Dana comes at 5 pm", want: 0},
		"a group":                     {said: "yes WRONG", unproven: "it came in a group", want: 0},
		"a change, sender not proven": {said: "yes WRONG", kind: api.WorkProposal, proven: func() error { return errors.New("not proven") }, want: 0},
		"a change, sender proven":     {said: "yes WRONG", kind: api.WorkProposal, proven: func() error { return nil }, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			c := newChat(t)
			p := c.pending("p1", "delete the old bucket", time.Hour)
			code := shownCode(c, p)
			if tc.kind != "" {
				if _, err := c.db.DB().Exec(`UPDATE proposals SET kind = ? WHERE id = ?`, tc.kind, p.ID); err != nil {
					t.Fatal(err)
				}
			}
			wrong := wrongOnes(code, 1)[0]
			said := strings.NewReplacer("WRONG", wrong, "WR ONG", wrong[:2]+" "+wrong[2:]).Replace(tc.said)
			tool := &proposalDecideTool{store: c.db, msg: said10(said, time.Now()), refused: c.m.refused, unproven: tc.unproven, proven: tc.proven,
				decide: func(store.StoredProposal, string, string, string) error { t.Error("decided"); return nil }}
			tool.first(context.Background())
			if n := wrongSoFar(p.ID); n != tc.want {
				t.Fatalf("counted %d, want %d", n, tc.want)
			}
			if tc.want == 0 {
				return
			}
			if _, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": "approve"}); err != nil {
				t.Fatal(err)
			}
			if n := wrongSoFar(p.ID); n != tc.want {
				t.Errorf("counted %d after the model's call, want %d", n, tc.want)
			}
		})
	}
}
