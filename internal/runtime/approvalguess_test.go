package runtime

import (
	"context"
	"errors"
	"fmt"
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
			if w != code && hasDigitAndLetter(w) && !numberWord(w) && !slices.Contains(out, w) {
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

// Many codes in one message are one try: only the one right after the yes could
// answer, and the right one behind it is not told apart and approves nothing.
func TestManyCodesInOneMessageAreOneTry(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(c, p)
	wrong := wrongOnes(code, 4)
	for n, last := range []string{wrong[3], code} {
		msg := said10("yes "+strings.Join(append(slices.Clone(wrong[:3]), last), " "), time.Now())
		tool := &proposalDecideTool{store: c.db, msg: msg, decide: func(store.StoredProposal, string, string, string) error { t.Error("decided"); return nil }}
		tool.first(context.Background())
		_, why := tool.answers(p, "yes")
		if why == nil || why.Error() != codeAnswer(codeWrong).Error() {
			t.Errorf("message %d is told %v", n, why)
		}
		if got := wrongSoFar(p.ID); got != n+1 {
			t.Errorf("after message %d there are %d tries", n, got)
		}
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("the right code is refused: %s", told)
	}
}

// The right code, in pieces and beside words of an answer, is no wrong one.
func TestTheRightCodeIsNoWrongOne(t *testing.T) {
	for _, own := range []string{"yes K7QMX", "yes K7 QMX", "yes k7 qmx ji", "Reply: yes K-7-Q-M-X thanks", "no K7 QMX"} {
		if n := wrongCodes(own, map[string]bool{"k7qmx": true}); n != 0 {
			t.Errorf("%q counts %d wrong codes", own, n)
		}
	}
	for own, want := range map[string]int{"yes": 0, "yes TRULY": 0, "yes 23456": 0, "ok great, thanks": 0, "yes k7 qmy": 1, "yes K7QMY": 1, "yes YES K8": 1, "yes 2ABCD 3ABCD": 1} {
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
		"alone, as the right one":     {said: "WRONG", want: 0},
		"in pieces":                   {said: "yes WR ONG", want: 1},
		"a time in a talk":            {said: "Dana comes at 5 pm", want: 0},
		"a reply, its quote sure":     {said: "[replying to: a b] yes WRONG", want: 1},
		"a quote with no sure end":    {said: "[replying to: a] b] yes WRONG", want: 0},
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

// everydayTalk is what people write while an approval waits. None of it may use
// up the operator's code.
var everydayTalk = []string{
	// times and days
	"ok, see you at 5 pm", "ok at 5 pm", "ok by 5 pm", "yes 5 pm", "ok 2:45 pm", "yes, 8.30 a.m.", "ok 5 baje", "haan 5 baje",
	"yes, call me at 5 pm", "no, 3 days is too long", "yes 3 days", "ok 2 weeks", "no 3 days", "ok 25 dec", "yes, 12 sept", "haan kal 7 baje aana",
	"theek hai, 5 baje milte hain", "nahi yaar, 8 baje tak late ho jayega", "ok 10 min mein aata hu", "haan 2 din baad",
	// prices and amounts
	"ok, pay Rs 450 now", "ok Rs 450", "yes 450 rs", "haan 500 de do", "no, 20 USD is too much", "yes 3 lakh", "ok 25 kg", "send 2 pcs",
	"theek hai 250 ka le lo", "nahi, 900 bahut zyada hai",
	// orders, flights, trains, cars, parcels
	"yes book BA 245", "ok, take the 6E 234 flight", "yes, my flight is AI 302 tomorrow", "ok, order 7K2 is late", "thanks, the parcel is A4B29",
	"no, order B2X9K is not mine", "please track A4B29", "ok the car is KA 05 MX 1234", "haan gaadi number DL 3C hai", "ok gate 7", "yes seat 4",
	"parcel ka code X7Y2Z hai", "send it to Dana by 5 pm", "PNR is K4TR7 ok",
	// names, places, versions
	"ok, Dana has 2 kids", "yes, Ravi ka flat 4B hai", "send Maya the 3rd page", "ok, use v2 for now", "yes bus 27 is fine", "haan, Sector 7 wala",
	"no, tell Kabir 4 people are coming", "ok chalo, 2 cup chai", "theek hai, room 3B mein aao", "ok, dinner is 4 days away",
}

// Everyday talk counts no wrong code, and leaves the right one as it was.
func TestEverydayTalkIsNoTry(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete the old bucket", time.Hour)
	code := shownCode(c, p)
	for _, said := range everydayTalk {
		tool := &proposalDecideTool{store: c.db, msg: said10(said, time.Now()), decide: func(store.StoredProposal, string, string, string) error { t.Errorf("%q decided", said); return nil }}
		tool.first(context.Background())
		if n := wrongSoFar(p.ID); n != 0 {
			t.Fatalf("%q counts %d wrong codes", said, n)
		}
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("the right code is refused after it: %s", told)
	}
}

// codeForms are ways to write an answer with a code, % its place and & its place
// in pieces; tries is whether a wrong code there is one.
var codeForms = map[string]bool{
	"yes %": true, "Yes, %.": true, "yes &": true, "& yes": true, "% ok": true, "ok % thanks": true, "haan %": true, "haan ji &": true, "👍 %": true, "Reply: yes %": true,
	"no %": true, "no &": true, "nahi %": true, "cancel & please": true, "yes % but only the old ones": true, "ok % for Dana": true,
	"%": false, "&": false, "please turn down &": false, "please turn down %": false, "thanks, the parcel is %": false, "what is %": false,
	"yes %?": false, "wait with %": false, "yes & but only the old ones": false, "ok, the order is %": false, "about & then": false, "yes \"%\"": false,
	"haan parcel % hai": false, "yes 2 %": false, "yes % %": true,
}

// A wrong code counts where the right one would be taken. Where it does not
// count, the right one decides nothing and gets the same reply, whatever the
// model takes the message for.
func TestAWrongCodeCountsOrIsToldAsTheRightOne(t *testing.T) {
	for form, tries := range codeForms {
		for _, decision := range []string{"approve", "reject"} {
			c := newChat(t)
			p := c.pending("p1", "delete the old bucket", time.Hour)
			code := shownCode(c, p)
			say := func(code string) (string, string) {
				said, chat := strings.NewReplacer("%", code, "&", code[:2]+" "+code[2:]).Replace(form), ""
				tool := &proposalDecideTool{store: c.db, msg: said10(said, time.Now()),
					refused: func(_ store.StoredProposal, word, why string) error { chat += word + ": " + why + "\n"; return nil },
					decide:  func(store.StoredProposal, string, string, string) error { return nil }}
				tool.first(context.Background())
				chat += "then\n" // what the message alone brings about, and what the model's call does
				res, err := tool.Execute(context.Background(), map[string]any{"id": p.ID, "decision": decision})
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("%s%v %s %v", chat, res.Output, res.Error, res.IsError), c.status(p)
			}
			wrong, _ := say(wrongOnes(code, 1)[0])
			n := wrongSoFar(p.ID)
			if (n > 0) != tries || n > 1 {
				t.Errorf("%q, %s: a wrong code counts %d", form, decision, n)
			}
			if tries {
				continue
			}
			if strings.Contains(wrong, codeAnswer(codeWrong).Error()) {
				t.Errorf("%q, %s: told of a wrong code that does not count: %q", form, decision, wrong)
			}
			right, status := say(code)
			if right != wrong || status != "pending" {
				t.Errorf("%q, %s: the wrong code is told %q, the right one %q (%s)", form, decision, wrong, right, status)
			}
			if now := approvalCodes.given(p.ID); now != code && now != "" {
				t.Errorf("%q, %s: the right code was replaced", form, decision)
			}
		}
	}
}

// No code is given that reads as a number with an everyday word.
func TestNoCodeReadsAsAnEverydayNumber(t *testing.T) {
	for _, w := range []string{"3days", "245pm", "at5pm", "5baje", "yes22", "25dec"} {
		if !numberWord(w) {
			t.Errorf("%q could be given as a code", w)
		}
	}
	for _, w := range []string{"k7qmx", "2abcd", "a4b29", "23456"} {
		if numberWord(w) {
			t.Errorf("%q is held for an everyday number", w)
		}
	}
}

// A yes to two approvals decides neither, uses up no code and no try, and is
// told once, whichever the model takes it for. Each code then still answers.
func TestAYesToTwoIsToldToAnswerEach(t *testing.T) {
	for _, form := range []string{"yes % @", "yes %, yes @", "yes %\nyes @", "ok % and @ please", "do it %, do it @"} {
		for _, decision := range []string{"approve", "reject"} {
			c := newChat(t)
			p, q := c.pending("p1", "delete the old bucket", time.Hour), c.pending("p2", "delete the new bucket", time.Hour)
			a, b := shownCode(c, p), shownCode(c, q)
			var told []string
			tool := &proposalDecideTool{store: c.db, msg: said10(strings.NewReplacer("%", a, "@", b).Replace(form), time.Now()),
				refused: func(_ store.StoredProposal, _, why string) error { told = append(told, why); return nil },
				decide:  func(store.StoredProposal, string, string, string) error { t.Errorf("%q decided", form); return nil }}
			tool.first(context.Background())
			for _, x := range []store.StoredProposal{p, q} {
				if _, err := tool.Execute(context.Background(), map[string]any{"id": x.ID, "decision": decision}); err != nil {
					t.Fatal(err)
				}
			}
			if len(told) != 1 || told[0] != errTwoCodes.Error() {
				t.Errorf("%q, %s: told %q", form, decision, told)
			}
			if wrongSoFar(p.ID)+wrongSoFar(q.ID) != 0 || approvalCodes.given(p.ID) != a || approvalCodes.given(q.ID) != b {
				t.Errorf("%q, %s: a try or a code is used up", form, decision)
			}
			for x, code := range map[*store.StoredProposal]string{&p: a, &q: b} {
				if ok, why := c.says(*x, "yes "+code); !ok {
					t.Errorf("%q: %s is refused afterwards: %s", form, x.ID, why)
				}
			}
		}
	}
}

// A second code that is nobody's is told apart only at the price of the first.
func TestAGuessBesideARightCodeClosesIt(t *testing.T) {
	c := newChat(t)
	p, q := c.pending("p1", "delete the old bucket", time.Hour), c.pending("p2", "delete the new bucket", time.Hour)
	a, b := shownCode(c, p), shownCode(c, q)
	guess := wrongOnes(b, 1)[0]
	c.says(p, "yes "+a+" "+guess)
	if c.status(p) != "rejected" || c.status(q) != "pending" {
		t.Errorf("p is %s, q is %s", c.status(p), c.status(q))
	}
}

// The words that say nothing are dropped only outside a phrase, for a no as well.
func TestFillersBesideACode(t *testing.T) {
	for said, want := range map[string]string{
		"do it K7QMX": "yes", "K7QMX go for it": "yes", "yes K7QMX, do it please": "yes", "send it now K7QMX": "yes", "i approve it K7QMX": "yes",
		"yes to K7QMX": "yes", "good to go K7QMX": "yes", "please do it K7QMX": "yes", "no to it K7QMX": "no", "i reject it K7QMX": "no",
		"it K7QMX": "", "don't do it K7QMX": "", "do it later K7QMX": "", "do it K7QMX for Dana": "",
	} {
		got := ""
		for _, w := range []string{"yes", "no"} {
			if names(w, "K7QMX", said) {
				got += w
			}
		}
		if got != want {
			t.Errorf("%q reads as %q, want %q", said, got, want)
		}
	}
}
