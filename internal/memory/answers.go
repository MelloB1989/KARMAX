package memory

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// What is so, worked out from what was said.
//
// A question ("staging host of X") has the values people gave for it. Which
// of them holds now is a pure function of everything said about it, in the
// order it was said, not the order it arrived. Nothing is edited in place, so
// a message that comes late, twice, changed or taken back needs no code of its
// own: the function runs again.

// Kind is how a claim was made. The reader decides it; the rules here act on it.
type Kind string

const (
	KindStated    Kind = "stated"    // said as a fact
	KindChanged   Kind = "changed"   // moved, or new from now on
	KindCorrected Kind = "corrected" // takes back a mistake, or settles a disagreement
	KindDiffers   Kind = "differs"   // what the speaker's own notes or papers say
	KindRecalled  Kind = "recalled"  // repeated or assumed in passing
	KindPlan      Kind = "plan"      // an idea, not decided
	KindJoke      Kind = "joke"      // not meant
	KindEnded     Kind = "ended"     // stopped being true
	KindNickname  Kind = "nickname"  // the value is another name for the subject
)

const (
	// disputeWindow is how close two people's plain statements must be to be a
	// disagreement; a later one is news.
	disputeWindow = 7 * 24 * time.Hour
	// oldTalk is how long after its end a value said again is only old talk.
	oldTalk = 14 * 24 * time.Hour
	// slipWindow is how soon a correction makes the value before it a slip,
	// which was never true.
	slipWindow = 24 * time.Hour
	// ideaDays is how long a plan, or an outsider's claim, is kept.
	ideaDays = 30
)

// Rules names rules to leave out, for tests that show each is needed.
type Rules uint

const (
	RuleOneQuestion    Rules = 1 << iota // a new wording is matched to the question it answers
	RuleAudience                         // only who was told may see it
	RuleLeaver                           // whoever left is told nothing
	RuleRepeat                           // said again: nothing written, the audience grows
	RuleUnsettled                        // jokes are dropped, plans marked
	RuleOutsider                         // an outsider's word is only a claim
	RuleExpiry                           // what ends on a date ends
	RuleSaidOrder                        // order is by when it was said
	RuleNicknames                        // a nickname is a name, not a fact
	RuleDispute                          // two plain statements are a dispute
	RuleLoopLogs                         // a loop's log is not a memory
	RuleOneLine                          // one line a question, current first, dated
	RuleOldTalk                          // a value said soon after its end is old talk
	RuleEnd                              // a new value ends the old one
	RuleNamedFirst                       // what the question names comes first
	RuleIdentity                         // a person is a person, not a name
	RuleOwnWords                         // a fact keeps the note's own words, and they are searched
	RuleEverySentence                    // no sentence of a note is lost without a reason code accepts
	RuleLinkBySubject                    // a change finds the old answer by what it is about and asks
	RuleDistinctValues                   // different numbers, dates, names or amounts are never one value
	RuleStatusKept                       // status news is kept for a while, not dropped
	RuleOnePlace                         // one place a question in the top results
	RuleNearRepeat                       // a repeat in nearly the same words is known in code
	RuleClaimActed                       // an outsider's claim acted on is not dropped after 30 days
)

// telling is one claim of one message.
type telling struct {
	ID       string    `json:"-"`
	Question string    `json:"-"`
	Message  string    `json:"-"`
	Kind     Kind      `json:"kind"`
	Subject  string    `json:"subject"`
	About    string    `json:"about"` // the subject as it was named, without a handle
	Handle   string    `json:"handle,omitempty"`
	What     string    `json:"what"`
	Value    string    `json:"value"`
	Text     string    `json:"text"`
	Words    string    `json:"words,omitempty"` // the note's own words it comes from
	Asked    []string  `json:"asked,omitempty"`
	By       string    `json:"by"` // a person's id
	ByName   string    `json:"by_name,omitempty"`
	Place    string    `json:"place,omitempty"`
	Outsider bool      `json:"outsider,omitempty"`
	At       time.Time `json:"at"`    // when it was said
	Heard    time.Time `json:"heard"` // when it arrived
	Until    time.Time `json:"until,omitzero"`
	Fades    time.Time `json:"fades,omitzero"`
	// Open is what nobody could decide yet, and Against what it may repeat or
	// replace: questions, and documents of plain memories. See undecided.go.
	Open    int      `json:"open,omitempty"`
	Against []string `json:"against,omitempty"`
	// Ends is the telling this one repeats for the question it makes out of date.
	Ends   string `json:"ends,omitempty"`
	Source Source `json:"source"`
}

// heldValue is one value of a question.
type heldValue struct {
	value    string
	from, to time.Time // to is zero while it holds
	until    time.Time // when it ends by itself
	disputed bool
	idea     bool // a plan; claim is an outsider's word
	claim    bool
	slip     bool     // corrected at once: it was never so
	ender    *telling // what ended it, nil if it ended by itself
	said     []telling
}

// fades is when nothing about a question is worth knowing any more, zero for
// never. It goes as a whole: without its newest value an old one would look
// like what is so.
func (q *question) fades() (at time.Time) {
	for _, t := range q.said {
		if t.Fades.IsZero() {
			return time.Time{}
		}
		at = laterOf(at, t.Fades)
	}
	return at
}

func (q *question) faded(now time.Time) bool {
	at := q.fades()
	return !at.IsZero() && !at.After(now)
}

// earliest is the first of two ends, zero being none.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

func (v *heldValue) live() bool { return v.to.IsZero() && !v.idea && !v.claim && !v.slip }

func (v *heldValue) over(at time.Time) bool { return !v.until.IsZero() && !v.until.After(at) }

// mentions reports that what was said of this value also names another one, as
// in "moved from A to B".
func (v *heldValue) mentions(value string) bool {
	n := normal(value)
	return n != "" && slices.ContainsFunc(v.said, func(t telling) bool {
		return (t.Kind == KindChanged || t.Kind == KindCorrected || t.ID == v.said[0].ID) && strings.Contains(" "+normal(t.Text)+" ", " "+n+" ")
	})
}

// settle works out a question's values from what was said about it.
func settle(said []telling, off Rules) []*heldValue {
	said = slices.Clone(said)
	slices.SortStableFunc(said, func(a, b telling) int {
		if off&RuleSaidOrder != 0 {
			return a.Heard.Compare(b.Heard)
		}
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		if c := a.Heard.Compare(b.Heard); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	var all []*heldValue
	for _, t := range said {
		all = add(all, t, off)
	}
	return all
}

func add(all []*heldValue, t telling, off Rules) []*heldValue {
	kind := t.Kind
	if off&RuleUnsettled != 0 && (kind == KindPlan || kind == KindJoke) {
		kind = KindStated
	}
	if t.Outsider && off&RuleOutsider == 0 || kind == KindPlan {
		return addIdea(all, t, kind)
	}
	if kind == KindEnded && t.Value != "" && find(all, t.Value) == nil && slices.ContainsFunc(all, (*heldValue).live) {
		kind = KindChanged // it says how things stand now
	}
	if kind == KindEnded {
		for _, v := range all {
			if v.live() {
				v.to, v.disputed, v.ender = t.At, false, &t
			}
		}
		return all
	}

	var cur *heldValue // the newest that holds and nobody disputes
	open := false      // a dispute nobody settled
	var lastSide time.Time
	for _, v := range all {
		if v.live() && v.over(t.At) {
			v.to = v.until // it ended by itself
		}
		if !v.live() {
			continue
		}
		if v.disputed {
			open = true
			lastSide = laterOf(lastSide, v.said[len(v.said)-1].At)
		} else if cur == nil || !v.from.Before(cur.from) {
			cur = v
		}
	}
	twin := find(all, t.Value)
	settles := kind == KindChanged || kind == KindCorrected
	passing := (kind == KindRecalled || kind == KindDiffers) && off&RuleDispute == 0

	if cur != nil && twin != cur && !settles && off&RuleOldTalk == 0 {
		// An old value assumed in passing settles nothing, nor does one that
		// the news of the current value named as the one before.
		if kind == KindRecalled && twin != nil || cur.mentions(t.Value) {
			return told(all, twin, t, off)
		}
	}
	if twin != nil {
		old := !twin.to.IsZero() && t.At.Sub(twin.to) <= oldTalk && kind == KindStated && off&RuleOldTalk == 0
		if twin.live() || passing || old {
			if settles {
				end(all, twin, t, false, off)
				twin.disputed = false
			}
			return told(all, twin, t, off)
		}
	}
	if !settles && off&RuleDispute == 0 && twin == nil {
		by := func(v *heldValue) string { return v.said[0].By }
		if open && (passing || t.At.Sub(lastSide) < disputeWindow) {
			return append(all, &heldValue{value: t.Value, from: t.At, until: t.Until, disputed: true, said: []telling{t}})
		}
		if cur != nil && (passing || t.By != by(cur) && t.At.Sub(cur.from) < disputeWindow) {
			cur.disputed = true
			return append(all, &heldValue{value: t.Value, from: t.At, until: t.Until, disputed: true, said: []telling{t}})
		}
	}
	slip := cur != nil && kind == KindCorrected && t.At.Sub(cur.from) < slipWindow
	end(all, twin, t, slip, off)
	if twin != nil { // it is back
		twin.from, twin.to, twin.disputed, twin.slip, twin.until, twin.ender = t.At, time.Time{}, false, false, t.Until, nil
		twin.said = append(twin.said, t)
		return all
	}
	return append(all, &heldValue{value: t.Value, from: t.At, until: t.Until, said: []telling{t}})
}

// end closes every value that holds but keep.
func end(all []*heldValue, keep *heldValue, t telling, slip bool, off Rules) {
	if off&RuleEnd != 0 {
		return
	}
	for _, v := range all {
		if v == keep || !v.live() {
			continue
		}
		if slip && !v.disputed && t.At.Sub(v.from) < slipWindow {
			v.slip = true
		}
		v.to, v.disputed, v.ender = t.At, false, &t
	}
}

// told adds who heard a value again, and a later end if one was given.
func told(all []*heldValue, v *heldValue, t telling, off Rules) []*heldValue {
	if v == nil || off&RuleRepeat != 0 {
		return all
	}
	v.said = append(v.said, t)
	if v.live() && !t.Until.IsZero() {
		v.until = t.Until
	}
	return all
}

func addIdea(all []*heldValue, t telling, kind Kind) []*heldValue {
	if kind == KindEnded || kind == KindRecalled && find(all, t.Value) != nil {
		return all
	}
	until := t.At.AddDate(0, 0, ideaDays)
	for _, v := range all {
		if (v.idea && !t.Outsider || v.claim && t.Outsider) && sameValue(v.value, t.Value) {
			v.until, v.said = until, append(v.said, t)
			return all
		}
	}
	return append(all, &heldValue{value: t.Value, from: t.At, until: until, idea: !t.Outsider, claim: t.Outsider, said: []telling{t}})
}

// find is a value among those that were given as facts.
func find(all []*heldValue, value string) *heldValue {
	var out *heldValue
	for _, v := range all {
		if !v.idea && !v.claim && sameValue(v.value, value) && (out == nil || normal(v.value) == normal(value)) {
			out = v
		}
	}
	return out
}

// wordsIn are a text's words, lower case, without punctuation.
func wordsIn(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) })
}

func normal(s string) string { return strings.Join(wordsIn(s), " ") }

// sameValue reports two ways to write one value: the same words, or all of one
// within the other. It is decided here, not by a model: values with other
// numbers, dates, versions or amounts are never the same, nor is a name with
// another name added to it ("Ilse" is "Ilse Varga", not "Ilse and Pavel").
func sameValue(a, b string) bool {
	if !slices.Equal(numbersIn(a), numbersIn(b)) {
		return false
	}
	a, b = canonNumbers(a), canonNumbers(b)
	x, y := normal(a), normal(b)
	if x == y {
		return true
	}
	if x == "" || y == "" {
		return false
	}
	short, long := a, b
	if len(x) > len(y) {
		x, y, short, long = y, x, b, a
	}
	if !strings.Contains(" "+y+" ", " "+x+" ") {
		return false
	}
	// What the longer adds may not name anything else; only right after the
	// shorter may it go on with the rest of a name.
	extra := wordsIn(long)
	for _, w := range wordsIn(short) {
		if i := slices.Index(extra, w); i >= 0 {
			extra = slices.Delete(extra, i, i+1)
		}
	}
	goesOn := strings.HasPrefix(y+" ", x+" ")
	for _, w := range strings.Fields(long) {
		w = strings.Trim(w, ".,;:!?\"'()")
		low := strings.ToLower(w)
		i := slices.Index(extra, low)
		if i < 0 {
			continue
		}
		extra = slices.Delete(extra, i, i+1)
		r, _ := utf8.DecodeRuneInString(w)
		switch {
		case low == "the" || low == "a" || low == "an":
		case !unicode.IsUpper(r):
			goesOn = false
		case !goesOn:
			return false
		}
	}
	return true
}

// addsNumber reports a text with a number, date or amount another has not.
func addsNumber(text, held string) bool {
	have := numbersIn(held)
	return slices.ContainsFunc(numbersIn(text), func(n string) bool { return !slices.Contains(have, n) })
}

// canonNumbers writes the numbers of a text one way, each as one word.
func canonNumbers(s string) string {
	if !strings.ContainsAny(s, "0123456789") {
		return s
	}
	return numberRe.ReplaceAllStringFunc(dated(s), func(n string) string {
		return "n" + strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) {
				return r
			}
			return 'x'
		}, unthousand(n))
	})
}

func unthousand(n string) string {
	if thousands.MatchString(n) {
		return strings.ReplaceAll(n, ",", "")
	}
	return n
}

// numberRe is a number as written: 4, 43,000, 2.1.3, 07:00, 2026-04-11.
var numberRe = regexp.MustCompile(`\d+(?:[.,:/-]\d+)*`)

// monthDate is a date with the month's name: "11 April 2026", "April 11, 2026".
var monthDate = regexp.MustCompile(`(?i)\b(?:(\d{1,2})(?:st|nd|rd|th)? (january|february|march|april|may|june|july|august|september|october|november|december),? (\d{4})|(january|february|march|april|may|june|july|august|september|october|november|december) (\d{1,2})(?:st|nd|rd|th)?,? (\d{4}))\b`)

// numbersIn are the numbers of a value, dates written one way, thousands
// without their commas, in order.
func numbersIn(s string) []string {
	if !strings.ContainsAny(s, "0123456789") {
		return nil
	}
	var out []string
	for _, n := range numberRe.FindAllString(dated(s), -1) {
		out = append(out, unthousand(n))
	}
	return out
}

// dated writes a date with the month's name as YYYY-MM-DD.
func dated(s string) string {
	if !strings.ContainsAny(s, "0123456789") {
		return s // most texts, and the search is slow
	}
	return monthDate.ReplaceAllStringFunc(s, func(d string) string {
		m := monthDate.FindStringSubmatch(d)
		day, month, year := m[1], m[2], m[3]
		if day == "" {
			day, month, year = m[5], m[4], m[6]
		}
		t, err := time.Parse("2 January 2006", day+" "+strings.ToUpper(month[:1])+strings.ToLower(month[1:])+" "+year)
		if err != nil {
			return d
		}
		return t.Format(time.DateOnly)
	})
}

var thousands = regexp.MustCompile(`^\d{1,3}(,\d{3})+$`)
