package runtime

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/withheld"
)

// The codes of approvals. A code is made with a key that only this process
// holds, in memory: no session, file or other process can work it out from what
// it knows of the approval. It stands for one approval's whole text as it was
// shown at one time, is taken once, and is in no message but the ones that ask
// for it; everything stored, published or logged has it masked. After a restart
// the old codes are void, and what still waits is shown again with new ones.

const (
	codeLength  = 5
	codeLetters = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	// wrongCodesMost is how many wrong codes one approval takes before its
	// code is void, and it is shown again with a new one.
	wrongCodesMost = 5
	// codeMask is what a code reads as where it may not be.
	codeMask = "(removed)"
)

// codeKeeper holds the codes this process has given.
type codeKeeper struct {
	key []byte
	mu  sync.Mutex
	by  map[string]*givenCode // by proposal id
	// carried are the ids of the messages that asked for an approval.
	carried map[string]bool
	// listed are the texts that others are shown as they are; a code is in none.
	listed func() ([]string, error)
	// drawn are codes on trial against them, and whether one came meanwhile
	// that has it.
	drawn map[string]bool
}

// givenCode is the code of one approval as it was shown.
type givenCode struct {
	code  string // in capitals
	text  string // what it stands for: textOf
	at    time.Time
	asks  map[string]bool // the textKeys of the messages that may carry it
	named time.Time       // when a message that does not ask for it named it
	wrong int
	// stands is that a message with it under all of the approval went.
	stands bool
}

func newCodeKeeper() *codeKeeper {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic("no randomness for the codes of approvals: " + err.Error())
	}
	return &codeKeeper{key: key, by: map[string]*givenCode{}, carried: map[string]bool{}, drawn: map[string]bool{}}
}

// approvalCodes is the process's codes. Every mirror uses it unless a test
// gives one its own, as a second process would have.
var approvalCodes = newCodeKeeper()

func init() { withheld.Set(approvalCodes) }

// textOf is all of an approval's words, each part kept apart.
func textOf(p store.StoredProposal) string {
	var b strings.Builder
	for _, s := range []string{p.ID, p.Title, p.Summary, p.ProposedAction} {
		fmt.Fprintf(&b, "%d:%s", len(s), s)
	}
	return b.String()
}

// codeFor is the code of p as it is now: the one given, or a new one when none
// was given here, it was void, or p's text changed since. A new one is in none
// of the listed texts, so that no list has to hide it.
func (k *codeKeeper) codeFor(p store.StoredProposal, now time.Time) string {
	text := textOf(p)
	for n := 0; ; {
		k.mu.Lock()
		if g := k.by[p.ID]; g != nil && g.text == text && g.named.IsZero() && g.wrong < wrongCodesMost {
			k.mu.Unlock()
			return g.code
		}
		var code string
		code, n = k.draw(text, now, n)
		k.drawn[code] = false
		listed := k.listed
		k.mu.Unlock()

		// Not under the lock: whoever stores a text holds the store and then
		// asks for it (Listed). A text is either stored by now, and read here,
		// or Listed after this, and noted in drawn.
		var texts []string
		var err error
		if listed != nil {
			texts, err = listed()
		}
		found := slices.ContainsFunc(texts, func(t string) bool { return hasCode(foldedCode(t), code) })

		k.mu.Lock()
		found = found || k.drawn[code]
		delete(k.drawn, code)
		if g := k.by[p.ID]; found || g != nil && g.text == text && g.named.IsZero() && g.wrong < wrongCodesMost {
			k.mu.Unlock()
			continue // drawn again, or given by another call meanwhile
		}
		g := &givenCode{code: code, text: text, at: now, asks: map[string]bool{}}
		if err != nil {
			g.named = now // nobody knows where else it stands: it is good for nothing
		}
		k.by[p.ID] = g
		k.mu.Unlock()
		return code
	}
}

// foldedCode is text as codes are looked for in it: its letters and digits as
// they are read, without what is between them.
func foldedCode(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r < utf8.RuneSelf {
			switch {
			case r >= 'A' && r <= 'Z':
				b.WriteByte(byte(r) + 'a' - 'A')
			case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
				b.WriteByte(byte(r))
			}
		} else if !unicode.IsMark(r) {
			if l := looksLike(r); l != 0 {
				b.WriteRune(l)
			}
		}
	}
	return b.String()
}

// hasCode reports code anywhere in a foldedCode text.
func hasCode(folded, code string) bool { return strings.Contains(folded, strings.ToLower(code)) }

// lists sets where the listed texts are read, nil for nowhere.
func (k *codeKeeper) lists(listed func() ([]string, error)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.listed = listed
}

// Listed is withheld.Lister.Listed: a code in texts is void. The operator's chat
// gets a new one when they answer with it, or when it is asked for.
func (k *codeKeeper) Listed(texts ...string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.by) == 0 && len(k.drawn) == 0 {
		return
	}
	now := time.Now()
	for _, text := range texts {
		folded := foldedCode(text)
		for _, g := range k.by {
			if g.named.IsZero() && hasCode(folded, g.code) {
				g.named = now
			}
		}
		for code := range k.drawn {
			k.drawn[code] = k.drawn[code] || hasCode(folded, code)
		}
	}
}

// draw is a code for text that is no other's, the n-th try or a later one, and
// the try after it. Call it with k.mu held.
func (k *codeKeeper) draw(text string, now time.Time, n int) (string, int) {
	taken := maps.Clone(k.drawn)
	for code := range taken {
		taken[code] = true
	}
	for _, g := range k.by {
		taken[g.code] = true
	}
	for ; ; n++ {
		mac := hmac.New(sha256.New, k.key)
		fmt.Fprintf(mac, "%s|%d|%d", text, now.UnixNano(), n)
		sum := mac.Sum(nil)
		code := make([]byte, codeLength)
		for i := range code {
			code[i] = codeLetters[int(sum[i])%len(codeLetters)]
		}
		if !taken[string(code)] && hasDigitAndLetter(string(code)) && !numberWord(string(code)) {
			return string(code), n + 1
		}
	}
}

// given is the code given here for p, "" for none.
func (k *codeKeeper) given(id string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	if g := k.by[id]; g != nil {
		return g.code
	}
	return ""
}

// asks lets text carry the code of id: it is a message that asks for it.
func (k *codeKeeper) asks(id, text string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if g := k.by[id]; g != nil {
		g.asks[k.keyOf(text)] = true
	}
}

// whose is the approval that own answers with its code, "" when it answers none
// so. A code in other words is passed over (answersWith). Of two codes only the
// first can answer, and two are refused there (anotherIn).
func (k *codeKeeper) whose(own string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	for id, g := range k.by {
		if answersWith(own, g.code) {
			return id
		}
	}
	return ""
}

// anotherIn reports the code of an approval other than id in own. It is asked
// only of a yes with the code of id and more, where a wrong code beside it
// closes id: so nobody learns from it for free that a code is right.
func (k *codeKeeper) anotherIn(own, id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	for other, g := range k.by {
		if _, _, ok := codeSpan(own, map[string]bool{strings.ToLower(g.code): true}); ok && other != id {
			return true
		}
	}
	return false
}

// stands records that the code given for id went out under all of it.
func (k *codeKeeper) stands(id string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if g := k.by[id]; g != nil {
		g.stands = true
	}
}

// sentAs records the id of a message that asks for an approval.
func (k *codeKeeper) sentAs(id string) {
	if id == "" {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.carried[id] = true
}

// Carries is withheld.Carrier.Carries: a message that asks for an approval.
func (k *codeKeeper) Carries(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.carried[id]
}

// lureReach is how many words after a yes may hold a piece of a code.
const lureReach = 12

// Lures is withheld.Lurer.Lures: while a code is open, text other than an
// approval's own request that asks for a yes with letters or digits after it
// that could make a code, in one piece or several ("yes PQB and then M3"). A
// word in capitals or with a digit, of code letters only and no longer than a
// code, is such a piece.
func (k *codeKeeper) Lures(text string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	open := false
	for _, g := range k.by {
		open = open || g.named.IsZero()
	}
	if !open {
		return false
	}
	key := k.keyOf(text)
	for _, g := range k.by {
		if g.asks[key] {
			return false
		}
	}
	words := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for i, w := range words {
		if strings.EqualFold(w, "yes") && makesCode(words[i+1:min(len(words), i+1+lureReach)]) {
			return true
		}
	}
	return false
}

// makesCode reports words after a yes of which some pieces, one after another,
// make exactly a code's length with a digit and a letter in it, as every code
// has: "PQB and then M3". A time, a count or an abbreviation alone ("at 5",
// "3 of them", "the PDF") makes none.
func makesCode(words []string) bool {
	var pieces []string
	for _, w := range words {
		if codePiece(w) {
			pieces = append(pieces, w)
		}
	}
	for i := range pieces {
		joined := ""
		for _, p := range pieces[i:] {
			if joined += p; len(joined) >= codeLength {
				break
			}
		}
		if len(joined) == codeLength && hasDigitAndLetter(strings.ToUpper(joined)) {
			return true
		}
	}
	return false
}

// codePiece reports a word that could be all or part of a code as written.
func codePiece(w string) bool {
	if w == "" || len(w) > codeLength {
		return false
	}
	digit := strings.ContainsAny(w, "0123456789")
	if !digit && strings.ToUpper(w) != w {
		return false
	}
	for _, r := range strings.ToUpper(w) {
		if !strings.ContainsRune(codeLetters, r) {
			return false
		}
	}
	return true
}

// void makes the code given for id void, as a message naming it does.
func (k *codeKeeper) void(id string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if g := k.by[id]; g != nil && g.named.IsZero() {
		g.named = time.Now()
	}
}

// codeVerdict is what a message's code says to one approval.
type codeVerdict int

const (
	codeNone    codeVerdict = iota // the message names no code
	codeRight                      // the code of this approval, and taken now
	codeNotHere                    // a code, but none was given here for it
	codeOther                      // the code of another approval
	codeNamed                      // its code, but another message named it since
	codeStale                      // its code, but for a text it no longer has
	codeWrong                      // a code that is nobody's
	codeVoid                       // one wrong code too many: it is void
)

// attempt counts the wrong codes that a message of the operator's chat tries,
// against every code that counts says it may use up: a wrong code is a try at
// each. One that has had wrongCodesMost of them is void from then on, also for
// the right code (take).
func (k *codeKeeper) attempt(own string, counts func(id string) bool) {
	k.mu.Lock()
	ids, codes := []string{}, map[string]bool{}
	for id, g := range k.by {
		ids = append(ids, id)
		codes[strings.ToLower(g.code)] = true
	}
	k.mu.Unlock()
	n := wrongCodes(own, codes)
	if n == 0 {
		return
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return !counts(id) })
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, id := range ids {
		if g := k.by[id]; g != nil {
			g.wrong += n
		}
	}
}

// spent reports a code that is void for the wrong ones tried.
func (k *codeKeeper) spent(id string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	g := k.by[id]
	return g != nil && g.wrong >= wrongCodesMost
}

// take reads the code in own as an answer to p. The right one is used up. The
// wrong ones are counted before (attempt). A right code that is no answer where
// it stands ("yes WRONG RIGHT") is not seen: one message tries one code.
func (k *codeKeeper) take(p store.StoredProposal, own string) codeVerdict {
	k.mu.Lock()
	defer k.mu.Unlock()
	g := k.by[p.ID]
	if g != nil && g.wrong >= wrongCodesMost && len(codeRuns(own)) > 0 {
		delete(k.by, p.ID)
		return codeVoid
	}
	if g != nil {
		if answersWith(own, g.code) {
			switch {
			case !g.named.IsZero():
				delete(k.by, p.ID)
				return codeNamed
			case g.text != textOf(p):
				delete(k.by, p.ID)
				return codeStale
			}
			delete(k.by, p.ID)
			return codeRight
		}
	}
	for _, o := range k.by {
		if answersWith(own, o.code) {
			return codeOther
		}
	}
	if !looksLikeCode(own) {
		return codeNone
	}
	if g == nil {
		return codeNotHere
	}
	return codeWrong
}

// hasDigitAndLetter reports a word with both, as every code has: an ordinary
// word, or a number, is never one.
func hasDigitAndLetter(w string) bool {
	return strings.ContainsFunc(w, unicode.IsDigit) && strings.ContainsFunc(w, unicode.IsLetter)
}

// looksLikeCode reports a word in own that is written as a code is: five of
// its letters, with a digit and a letter. An ordinary word after a yes is none.
func looksLikeCode(own string) bool {
	return slices.ContainsFunc(codeRuns(own), func(r codeRun) bool { return len(r.words) == 1 })
}

// codeRun is a run of whole words that reads as a code could: a wrong code, or
// a right one, in any way of writing that codeSpan takes for one.
type codeRun struct {
	read     string // in lower case
	words    []string
	from, to int
}

// codeRuns are all such runs in own. They may overlap.
func codeRuns(own string) []codeRun {
	var words []codeRun
	for _, l := range lettersOf(own) {
		if l.starts {
			words = append(words, codeRun{from: l.from})
		}
		w := &words[len(words)-1]
		w.read, w.to = w.read+string(l.r), l.to
	}
	var out []codeRun
	for i := range words {
		run := codeRun{from: words[i].from}
		for _, w := range words[i:] {
			run.read, run.words, run.to = run.read+w.read, append(run.words, w.read), w.to
			if len(run.read) >= codeLength {
				break
			}
		}
		if len(run.read) == codeLength && hasDigitAndLetter(run.read) && strings.Trim(strings.ToUpper(run.read), codeLetters) == "" {
			out = append(out, run)
		}
	}
	return out
}

// answersWith reports own to be an answer with code: a yes or a no with it and
// nothing more, or a yes with it and a condition. This is the one rule for where
// a code is read at all. A wrong code counts where the right one would be taken,
// and only there; anywhere else both are words like any other, so talk uses up
// no code, and no reply tells the right one from a wrong one that did not count.
func answersWith(own, code string) bool {
	return names("yes", code, own) || names("no", code, own) || conditional(own, code)
}

// codesTried are the runs in own that would answer an approval if they were its
// code. No word of an answer has a digit and a condition comes after the code,
// so only a run with the first digit in own can be one.
func codesTried(own string) []codeRun {
	letters := lettersOf(own)
	first := slices.IndexFunc(letters, func(l codeLetter) bool { return unicode.IsDigit(l.r) })
	if first < 0 {
		return nil
	}
	at := letters[first].from
	return slices.DeleteFunc(codeRuns(own), func(r codeRun) bool {
		return r.from > at || r.to <= at || numberWord(r.read) || !answersWith(own, r.read)
	})
}

// wrongCodes is how many wrong codes own tries; codes are the right ones.
func wrongCodes(own string, codes map[string]bool) int {
	runs := codesTried(own)
	var right []codeRun
	for _, r := range runs {
		if codes[r.read] {
			right = append(right, r)
		}
	}
	n := 0
	for _, r := range runs {
		if !slices.ContainsFunc(right, func(o codeRun) bool { return r.from < o.to && o.from < r.to }) {
			n++
		}
	}
	return n
}

// everydayWords stand beside a number in short answers: "ok 5 baje", "yes, 3
// days", "ok 2:45 pm", "ok by 445". Only words of a code's letters matter.
var everydayWords = wordList(
	"am", "pm", "baje", "bje", "sec", "secs", "hr", "hrs", "day", "days", "week", "year", "yr", "yrs",
	"jan", "feb", "mar", "apr", "may", "jun", "june", "jul", "july", "aug", "sep", "sept", "dec", "st", "nd", "rd", "th",
	"rs", "usd", "eur", "aed", "lakh", "kg", "kgs", "km", "kms", "cm", "mm", "ft", "ml", "gb", "mb", "pcs", "ppl", "each", "max",
	"at", "by", "tak", "gate", "seat", "flat", "lane", "page", "part", "step", "bus", "cab",
)

// numberWord reports what reads as numbers beside such words or words of an
// answer: "3days", "245pm", "at5pm". It is never given as a code, so it is no
// try at one either.
func numberWord(read string) bool {
	words := strings.FieldsFunc(strings.ToLower(read), unicode.IsDigit)
	return len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return !everydayWords[w] && !isAnswerWord(w) })
}

// mask masks the codes given here in text, but for those that keep says may
// stay, and reports the ones it masked. Call it with k.mu held.
//
// anywhere masks a code also where it is part of a longer word: what a session
// reads must not hold it at all, whatever stands before or after it.
func (k *codeKeeper) mask(text string, keep func(*givenCode) bool, anywhere bool) (string, []*givenCode) {
	codes, set := map[string]*givenCode{}, map[string]bool{}
	for _, g := range k.by {
		codes[strings.ToLower(g.code)] = g
		set[strings.ToLower(g.code)] = true
	}
	if len(set) == 0 {
		return text, nil
	}
	var b strings.Builder
	var found []*givenCode
	for {
		from, to, ok := codeSpanIn(text, set, anywhere)
		if !ok {
			return b.String() + text, found
		}
		read := ""
		for _, r := range text[from:to] {
			if l := looksLike(r); l != 0 {
				read += string(l)
			}
		}
		g := codes[read]
		if g != nil && keep(g) {
			b.WriteString(text[:to])
		} else {
			if g != nil {
				found = append(found, g)
			}
			b.WriteString(text[:from] + codeMask)
		}
		text = text[to:]
	}
}

// Mask is withheld.Keeper.Mask: every code is masked.
func (k *codeKeeper) Mask(text string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out, _ := k.mask(text, func(*givenCode) bool { return false }, true)
	return out
}

// Cut is withheld.Cutter.Cut: every code is cut out.
func (k *codeKeeper) Cut(text string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out, _ := k.mask(text, func(*givenCode) bool { return false }, true)
	return strings.ReplaceAll(out, codeMask, "")
}

// Out is withheld.Keeper.Out: a message keeps the codes it asks for; any other
// code in it is masked, and void from then on.
func (k *codeKeeper) Out(text string) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	key := k.keyOf(text)
	out, found := k.mask(text, func(g *givenCode) bool { return g.asks[key] }, false)
	now := time.Now()
	for _, g := range found {
		g.named = now
	}
	return out, len(found) > 0
}

// keyOf is the key of a message by its words without any code, so that one
// masked on the way is still the message that asked. Call it with k.mu held.
func (k *codeKeeper) keyOf(text string) string {
	all, _ := k.mask(text, func(*givenCode) bool { return false }, false)
	return textKey(all)
}

// forget drops what this process gave, as a restart does.
func (k *codeKeeper) forget() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.by = map[string]*givenCode{}
}
