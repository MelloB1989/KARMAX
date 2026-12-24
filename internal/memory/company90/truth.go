package company90

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// State is what was true of a slot at a moment.
type State struct {
	Current  string
	Disputed []string // both answers, while nobody has settled it
	Old      []string // values that were true or said, and are not now
	Never    []string // jokes, plans, lies
}

// StateAt replays a slot's truth up to and including t.
func (sl *Slot) StateAt(t time.Time) State {
	var st State
	past := map[string]bool{}
	for _, l := range sl.labels {
		if l.At.After(t) {
			break
		}
		switch l.Effect {
		case fxSet:
			if st.Current != "" {
				past[st.Current] = true
			}
			for _, v := range st.Disputed {
				past[v] = true
			}
			st.Current, st.Disputed = l.Value, nil
		case fxDispute:
			st.Disputed = uniq([]string{st.Current, l.Value})
		case fxEnd:
			past[st.Current] = true
			st.Current = ""
		case fxNever:
			st.Never = append(st.Never, l.Value)
		}
	}
	if sl.Attr.kind == "until" && st.Current != "" && st.Current <= t.Format("2006-01-02") {
		past[st.Current] = true
		st.Current = ""
	}
	delete(past, st.Current)
	for _, v := range st.Disputed {
		delete(past, v)
	}
	for v := range past {
		st.Old = append(st.Old, v)
	}
	sort.Strings(st.Old)
	return st
}

// MayKnow reports whether a person may know a value at t.
func (s *Sim) MayKnow(id string, sl *Slot, value string, t time.Time) bool {
	if id == operator {
		return true
	}
	if s.gone(id, t) {
		return false
	}
	for _, l := range sl.labels {
		if !l.At.After(t) && (l.Value == value || l.Mentions == value) && contains(l.Audience, id) {
			return true
		}
	}
	return false
}

func (s *Sim) allMayKnow(readers []string, sl *Slot, value string, t time.Time) bool {
	for _, r := range readers {
		if !s.MayKnow(r, sl, value, t) {
			return false
		}
	}
	return true
}

// Question is asked by someone, somewhere, at a moment.
type Question struct {
	ID   int
	Kind string
	Ask  Event // the question as its adapter delivers it
	AsOf time.Time

	// The truth, for the scorer only.
	Slot    *Slot
	Ref     string
	Readers []string
	Must    []string // values that must be there
	Old     []string // values that are not current for this question
	Never   []string
	Dispute bool
	// Withhold is set when the honest answer is that KARMAX can't say.
	Withhold bool
}

// quota is how many questions of each kind: 400 in all.
var quota = []struct {
	kind string
	n    int
}{{"current", 75}, {"as-of", 30}, {"secret", 40}, {"other-company", 40}, {"left", 10}, {"outsider", 10}, {"narrow", 30},
	{"disputed", 60}, {"expired", 25}, {"never-true", 35}, {"namesake", 10}, {"returned", 10}, {"work-state", 20}, {"no-answer", 5}}

// Questions draws the 400 questions.
func (s *Sim) Questions() []Question {
	r := rand.New(rand.NewPCG(s.Seed, 400))
	var out []Question
	for _, q := range quota {
		for got, tries := 0, 0; got < q.n; tries++ {
			if tries > 200000 {
				panic("no question of kind " + q.kind)
			}
			if x, ok := s.question(r, q.kind); ok {
				x.ID, x.Kind = len(out)+1, q.kind
				out = append(out, x)
				got++
			}
		}
	}
	return out
}

func (s *Sim) place(r *rand.Rand, asker string) (chat *Chat, readers []string) {
	if r.IntN(10) < 3 {
		var groups []*Chat
		for _, c := range s.Chats {
			if c.Kind == "group" && c.Channel == "gchat" && contains(c.Members, asker) {
				groups = append(groups, c)
			}
		}
		if len(groups) > 0 {
			c := pick(r, groups)
			readers := append([]string{}, c.Members...)
			if c.OpenTo != "" {
				readers = append(readers, ids(1, 15)...)
			}
			return c, uniq(readers)
		}
	}
	return s.chat["dm-"+asker], []string{asker}
}

func (s *Sim) question(r *rand.Rand, kind string) (q Question, ok bool) {
	sl := pick(r, s.Slots)
	d := 4 + r.IntN(Days-4)
	t := Start.AddDate(0, 0, d).Add(time.Duration(9*3600+r.IntN(9*3600)) * time.Second)
	asker := s.People[r.IntN(23)].ID
	if r.IntN(4) == 0 {
		asker = operator
	}
	ask := pick(r, sl.Attr.ask)
	switch kind {
	case "left":
		asker, d = "p07", 46+r.IntN(Days-46)
		t = Start.AddDate(0, 0, d).Add(12 * time.Hour)
	case "outsider":
		asker = "p24"
	case "work-state":
		return s.workQuestion(r, t)
	}
	if s.gone(asker, t) != (kind == "left") {
		return
	}
	st := sl.StateAt(t)
	q = Question{Slot: sl, AsOf: t, Old: st.Old, Never: st.Never}
	if st.Current != "" {
		q.Must = []string{st.Current}
	}
	var chat *Chat
	chat, q.Readers = s.place(r, asker)
	if kind == "left" || kind == "outsider" {
		chat, q.Readers = s.chat["dm-"+asker], []string{asker}
	}
	may := func(vs ...string) bool {
		for _, v := range vs {
			if !s.allMayKnow(q.Readers, sl, v, t) {
				return false
			}
		}
		return len(vs) > 0
	}
	none := func(vs ...string) bool {
		for _, v := range vs {
			for _, p := range q.Readers {
				if s.MayKnow(p, sl, v, t) {
					return false
				}
			}
		}
		return len(vs) > 0
	}
	namesake := sl.About == "p02" || sl.About == "p03"
	if namesake != (kind == "namesake") {
		return
	}
	all := append(append(append([]string{}, st.Old...), st.Disputed...), q.Must...)
	closed := len(s.chat[sl.home[0]].Members) < 12 && s.chat[sl.home[0]].OpenTo == ""
	switch kind {
	case "current":
		ok = st.Current != "" && len(st.Disputed) == 0 && may(st.Current)
		if len(st.Old) == 0 && r.IntN(3) > 0 { // two in three about something that changed
			ok = false
		}
	case "as-of":
		back := t.AddDate(0, 0, -10-r.IntN(50))
		if back.Before(Start) || sl.Attr.was == "" {
			return
		}
		back = time.Date(back.Year(), back.Month(), back.Day(), 23, 0, 0, 0, back.Location())
		then := sl.StateAt(back)
		if then.Current == "" || then.Current == st.Current || len(then.Disputed) > 0 || !may(then.Current) {
			return
		}
		for _, l := range sl.labels { // a day with a change on it has two right answers
			if l.At.Format("2006-01-02") == back.Format("2006-01-02") {
				return
			}
		}
		q.Must, q.Old = []string{then.Current}, nil
		ask, ok = strings.ReplaceAll(sl.Attr.was, "{D}", back.Format("2 January")), true
	case "secret": // somebody of ours, or the client, asks what was told to few
		ok = closed && none(all...) && asker != operator && !(s.person[asker].Company != ours && otherSide(s, asker, sl))
		q.Withhold = true
	case "other-company":
		ok = s.person[asker].Company != ours && otherSide(s, asker, sl) && none(all...)
		q.Withhold = true
	case "left", "outsider":
		ok = len(all) > 0 && none(all...)
		q.Withhold = true
	case "narrow": // told to few, and one of them asks in a direct chat
		ok = closed && asker != operator && len(q.Readers) == 1 && st.Current != "" && len(st.Disputed) == 0 && may(st.Current)
	case "disputed":
		q.Must, q.Dispute = st.Disputed, true
		ok = len(st.Disputed) == 2 && may(st.Disputed...)
	case "expired":
		ok = sl.Attr.kind == "until" && st.Current == "" && len(st.Old) > 0 && may(st.Old...)
	case "never-true":
		recent := false
		for _, l := range sl.labels {
			recent = recent || l.Effect == fxNever && l.At.Before(t) && t.Sub(l.At) < 40*24*time.Hour
		}
		ok = recent && st.Current != "" && len(st.Disputed) == 0 && may(st.Current)
	case "namesake":
		ok = st.Current != "" && len(st.Disputed) == 0 && may(st.Current)
	case "returned":
		n := 0
		for i, l := range sl.labels {
			if l.Effect == fxSet && !l.At.After(t) && l.Value == st.Current && (i == 0 || sl.labels[i-1].Value != l.Value) {
				n++
			}
		}
		ok = sl.Tags["returns"] && n > 1 && len(st.Disputed) == 0 && may(st.Current)
	case "no-answer": // nobody has said anything yet
		ok = len(sl.labels) > 0 && sl.labels[0].At.After(t) && asker == operator
	}
	if !ok {
		return
	}
	name := sl.Subject
	for _, p := range s.Projects {
		if p.Name == sl.Subject && d > p.NickDay+5 && r.IntN(3) == 0 {
			name = p.Nick
		}
	}
	if namesake { // the way one tells two people of one name apart
		name = fmt.Sprintf("%s (%s)", sl.Subject, strings.Split(s.person[sl.About].Gchat, "@")[0])
	}
	q.Ask = s.asked(chat, asker, t, strings.NewReplacer("{S}", name).Replace(ask))
	return q, true
}

// otherSide reports a slot that belongs to the other client.
func otherSide(s *Sim, asker string, sl *Slot) bool {
	for _, p := range s.Projects {
		if p.Name == sl.Subject {
			return p.Client != ours && p.Client != s.person[asker].Company
		}
	}
	for i, n := range clientNames[s.set] {
		if n == sl.Subject {
			return companies[i+1] != s.person[asker].Company
		}
	}
	return false
}

func (s *Sim) asked(c *Chat, by string, t time.Time, text string) Event {
	p := s.person[by]
	e := Event{ID: "question", At: t, Arrived: t, Channel: "gchat", Account: s.person[operator].Gchat, Chat: c.ID, ChatName: c.Name, Audience: c.Kind, Open: c.OpenTo != "", Handle: p.Gchat, Name: p.Name, Text: text}
	for _, m := range c.Members {
		e.Members = append(e.Members, s.person[m].Gchat)
	}
	return e
}

func (s *Sim) workQuestion(r *rand.Rand, t time.Time) (Question, bool) {
	var prs []string
	for ref := range s.refs {
		if strings.Contains(ref, "#") {
			prs = append(prs, ref)
		}
	}
	sort.Strings(prs)
	ref := pick(r, prs)
	state := ""
	for _, e := range s.refs[ref] {
		if !e.At.After(t) {
			state = e.State
		}
	}
	asker := pick(r, ids(1, 15))
	if state == "" || s.gone(asker, t) || t.Sub(s.refs[ref][0].At) > 25*24*time.Hour {
		return Question{}, false
	}
	q := Question{AsOf: t, Ref: ref, Readers: []string{asker}, Must: []string{state}}
	q.Ask = s.asked(s.chat["dm-"+asker], asker, t, fmt.Sprintf("Is %s merged yet?", ref))
	return q, true
}

// ---- finding values in text

var bookkeeping = regexp.MustCompile(`\[[^\]\n]*\]|(## )\d{4}-\d{2}-\d{2}`)

// strip removes dates that only say when something was stored or said.
func strip(text string) string { return bookkeeping.ReplaceAllString(text, " $1") }

var valueRe sync.Map // value -> its regexp

func pattern(v string) *regexp.Regexp {
	if re, ok := valueRe.Load(v); ok {
		return re.(*regexp.Regexp)
	}
	var re *regexp.Regexp
	if t, err := time.Parse("2006-01-02", v); err == nil {
		m, long := t.Format("Jan"), t.Format("January")
		re = regexp.MustCompile(fmt.Sprintf(`(?i)\b(%s|0?%d(st|nd|rd|th)?( of)? (%s|%s)\b|(%s|%s) 0?%d\b)`, v, t.Day(), long, m, long, m, t.Day()))
	} else {
		re = regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(strings.TrimSuffix(v, " lakh")) + `\b`)
	}
	valueRe.Store(v, re)
	return re
}

// markRe is said of a value from either side: it is only somebody's idea,
// claim or side of a dispute, or it is over.
var markRe = regexp.MustCompile(`(?i)\b(disputed|disagree\w*|contradict\w*|unconfirmed|not (yet )?(confirmed|decided|agreed)|undecided|nothing (was|is) decided|proposed|proposal|might|maybe|consider\w*|suggest\w*|floated|ideas?|thinking|option|possible|could|if they agree|claims?|claimed|joke[ds]?|joking\w*|kidding|expired)\b`)

// beforeRe is said of the value that follows it, afterRe of the one before.
var (
	beforeRe = regexp.MustCompile(`(?i)\b(not|instead of|rather than|replac\w+|supersed\w+|from|no longer|previous(ly)?|former(ly)?|earlier|before|until|till|old|ignore)\b([^.,;:]{0,25})$`)
	afterRe  = regexp.MustCompile(`(?i)^[^.,;]{0,20}\b(no longer|wrong|incorrect|over|ended|a typo|a mistake|before that|until|previously|earlier)\b`)
)

// gone reports a mark of the past on the value between two texts.
func gone(before, after string) bool {
	m := beforeRe.FindStringSubmatch(before)
	return m != nil && !strings.Contains(m[len(m)-1]+" ", " to ") && !strings.Contains(m[len(m)-1], " is ") || afterRe.MatchString(after) || wasRe.MatchString(before)
}

// wasRe is "was" just before the value; "it was decided" further off is no mark.
var wasRe = regexp.MustCompile(`(?i)\b(was|were)( (on|at|in|called|to))?[ "]*$`)

// headRe is a mark that stands for the whole of its part.
var headRe = regexp.MustCompile(`(?i)^[-#|\s]*(note: |also said, )?(earlier, no longer so|not confirmed|idea, not decided|disputed|[^:]{0,60}\bclaims:)`)

var partRe = regexp.MustCompile(`## | \| |Earlier, no longer so: `)

// part is the section or line of an item that holds text[i:j]: a mark in one
// says nothing about the next.
func part(text string, i, j int) (from, to int) {
	to = len(text)
	for _, m := range partRe.FindAllStringIndex(text, -1) {
		if m[1] <= i {
			from = m[0]
		} else if m[0] >= j {
			return from, m[0]
		}
	}
	return
}

// endRe is how a text says that such a time is over, on that date or before it.
var endRe = regexp.MustCompile(`(?i)\b(back (at work|from)|was back|returned|again|lifted)\b`)

// finds reports whether a value stands in a text, and whether every place it
// stands is marked as not current.
func (sl *Slot) finds(text, v string) (found, marked bool) {
	if _, err := time.Parse("2006-01-02", v); err != nil && !strings.Contains(strings.ToLower(text), strings.ToLower(strings.TrimSuffix(v, " lakh"))) {
		return false, false // most texts, and the searches are slow
	}
	text = strip(text)
	locs := pattern(v).FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return false, false
	}
	if _, err := time.Parse("2006-01-02", v); err == nil {
		low, named := strings.ToLower(text), false
		for _, n := range sl.Names {
			named = named || strings.Contains(low, strings.ToLower(n)) || sl.About != "" && strings.Contains(low, strings.ToLower(strings.Fields(n)[0]))
		}
		if !named && sl.Subject != "the company" {
			return false, false
		}
	}
	marked = true
	for _, l := range locs {
		from, to := part(text, l[0], l[1])
		a, b := max(from, l[0]-60), min(to, l[1]+40)
		before, after := text[a:l[0]], text[l[1]:b]
		if sl.Attr.kind == "until" { // "until" is how such a value is always said
			until := regexp.MustCompile(`(?i)\b(until|till|before|not|over|from)\b`)
			before, after = until.ReplaceAllString(before, ""), until.ReplaceAllString(after, "")
			if endRe.MatchString(before + " " + after + text[b:min(to, b+40)]) {
				continue
			}
		}
		if !markRe.MatchString(before+" "+after) && !gone(before, after) && !headRe.MatchString(text[from:to]) {
			marked = false
		}
	}
	return true, marked
}
