package runtime

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"golang.org/x/text/unicode/norm"
)

// What the operator's own words say to an approval. The agent's model reads
// their message too, but it can be mistaken or talked into something, so its
// word that they agreed is not enough.

type answer int

const (
	unclear answer = iota // for the decision model, or to be asked again
	saysYes
	saysNo
	saysWait // or says to wait, or no to a part
	notOwn   // holds words of somebody else
)

// A plain yes is a small closed grammar, read over the whole message: phrases
// of agreement, filler and thanks, in any order, at least one of agreement, and
// nothing else but the signs that end a sentence. Whatever else it holds (a
// time, an amount, a name, a condition, a question) makes it no plain yes, and
// the operator is asked again; no model reads it.
var (
	yesWords = wordList(
		"yes", "yep", "yeah", "yup", "yess", "ok", "okay", "okey", "okk", "okie", "sure", "approve", "approved", "i approve", "approve it",
		"agreed", "i agree", "agree", "confirm", "confirmed", "go ahead", "go on", "go", "do it", "please do", "go for it", "proceed",
		"send it", "send", "send it now", "sounds good", "looks good", "lgtm", "good to go", "fine", "alright", "all right",
		"of course", "absolutely", "definitely", "sure thing", "can do", "will do",
		"haan", "haa", "han", "haanji", "haan ji", "ji haan", "theek hai", "thik hai", "theek", "thik", "bilkul", "zaroor", "zarur",
		"kar do", "kardo", "karo", "kar dijiye", "kar dijiyega", "bhej do", "bhejdo", "bhej dijiye", "bhejo", "chalo", "chalega", "ho jaye",
		"हाँ", "हां", "जी", "ठीक है", "कर दो", "करो", "कर दीजिए", "कर दीजिये", "भेज दो", "बिल्कुल",
		"avunu", "sare", "cheyyi", "అవును", "సరే", "seri", "aama", "ஆமாம்", "சரி", "ಹೌದು", "ಸರಿ", "হ্যাঁ", "ঠিক আছে",
		"sí", "si", "vale", "de acuerdo", "adelante", "oui", "d accord", "vas y", "ja", "einverstanden", "genehmigt", "mach das",
		"sim", "sì", "va bene", "да", "نعم", "是", "好", "好的", "同意", "はい", "네",
	)
	// courtesies go with an agreement and are none by themselves.
	courtesies = wordList("please", "ji", "pls", "plz", "sir", "boss", "bhai", "bhaiya", "yaar", "bro", "dude", "भाई", "just", "then",
		"no problem", "no problems", "no issue", "no issues", "no worries", "cool", "great", "perfect", "nice", "good", "fine then",
		"thanks", "thank you", "thank u", "thanks a lot", "many thanks", "thx", "ty", "cheers", "shukriya", "dhanyavaad", "dhanyawad",
		"धन्यवाद", "शुक्रिया", "merci", "danke", "gracias")
	// yesSigns are emoji that agree by themselves; courtesySigns go with an
	// agreement; any other sign is no plain yes.
	yesSigns      = "👍✅👌"
	courtesySigns = "🙏🙂😊❤🏻🏼🏽🏾🏿\ufe0f"
	// endSigns end or part a sentence and change nothing.
	endSigns = ".,;:!।。、-–—"
)

// isAnswerWord reports a word that the grammar of an answer knows.
func isAnswerWord(w string) bool {
	return yesWords[w] || courtesies[w] || refusals[w] || waiting[w]
}

// refusals are a no when a message begins with one; waiting makes it none, and
// either makes a message no yes, wherever it stands.
var (
	refusals = wordList(
		"no", "nope", "nah", "never", "don t", "dont", "do not", "cancel", "reject", "rejected", "decline",
		"nahi", "nahin", "nahii", "mat", "नहीं", "नही", "मत", "vaddu", "వద్దు", "illa", "vendam", "வேண்டாம்", "nein", "non", "não", "нет", "لا",
	)
	waiting = wordList("not", "stop", "wait", "hold", "later", "unless", "but", "ruko", "ruk", "baad", "रुको", "nicht", "warte", "pas", "attends", "nunca", "espera")
)

// firstWords begin a question that has no question mark.
var firstWords = wordList("what", "why", "who", "whose", "which", "when", "where", "how", "is", "are", "was", "does", "did", "can", "could",
	"should", "shall", "will", "would", "kya", "kyu", "kyun", "kyon", "kaun", "kab", "kaise", "क्या", "क्यों", "कौन")

// phrase is how many words at the start of words are one entry of list, the
// longest there is; 0 for none.
func phrase(words []string, list map[string]bool) int {
	for n := min(len(words), 3); n > 0; n-- {
		if list[strings.Join(words[:n], " ")] {
			return n
		}
	}
	return 0
}

func wordList(list ...string) map[string]bool {
	out := map[string]bool{}
	for _, w := range list {
		out[strings.Join(spoken(comms.Plain(w)), " ")] = true
	}
	return out
}

// spoken are the words of a text, with the signs that some scripts write their
// vowels with.
func spoken(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return notInWord(r) && !unicode.IsMark(r) })
}

const (
	// answerMost is the longest answer worth judging, in letters: what is
	// longer is a page, and not an answer.
	answerMost = 400
	// sureYes is how sure the decision model must be, twice.
	sureYes = 0.95
)

// answerOf reads own, which is Plain.
func answerOf(own string) answer {
	words := spoken(own)
	if strings.ContainsAny(own, "?¿؟") {
		return saysWait
	}
	quotes := strings.ContainsAny(own, "\"“”„`«»") || strings.Contains(strings.ToLower(own), "[replying to")
	plain := !quotes && !hasOddSign(own)
	if plain && !strings.Contains(own, "..") && plainYes(own, words) {
		return saysYes
	}
	if len(words) > 0 && firstWords[words[0]] {
		return saysWait
	}
	no, wait, yes := false, false, false
	for i := 0; i < len(words); {
		rest := words[i:]
		if n := phrase(rest, courtesies); n > 0 {
			i += n
			continue
		}
		no = no || phrase(rest, refusals) > 0
		wait = wait || phrase(rest, waiting) > 0
		// "approve" is also what a no is about, as in "don't approve it".
		yes = yes || phrase(rest, yesWords) > 0 && !strings.HasPrefix(rest[0], "approve") && !slices.Contains([]string{"do", "karo", "kar", "करो", "कर"}, rest[0])
		i++
	}
	switch {
	case no && !wait && !yes && plain && phrase(words, refusals) > 0:
		return saysNo
	case no || wait:
		return saysWait
	case quotes:
		return notOwn
	}
	return unclear
}

func plainYes(own string, words []string) bool {
	agrees := strings.ContainsAny(own, yesSigns)
	for _, r := range own {
		if notInWord(r) && !unicode.IsMark(r) && !unicode.IsSpace(r) && !strings.ContainsRune(yesSigns+courtesySigns+endSigns+"'’\ufe0f", r) {
			return false
		}
	}
	for i := 0; i < len(words); {
		n := phrase(words[i:], yesWords)
		agrees = agrees || n > 0
		if n = max(n, phrase(words[i:], courtesies)); n == 0 {
			return false
		}
		i += n
	}
	return agrees
}

// hasOddSign reports a sign that is no punctuation: it can turn an answer round.
func hasOddSign(own string) bool {
	return strings.ContainsFunc(own, func(r rune) bool {
		return notInWord(r) && !unicode.IsMark(r) && !unicode.IsSpace(r) && !strings.ContainsRune(endSigns+"'’"+yesSigns+courtesySigns+"\ufe0f", r)
	})
}

// fillers say nothing beside a code. "reply" is the start of the last line of
// the request, copied whole.
var fillers = wordList("i", "it", "to", "reply")

// withoutFillers drops the fillers from words, but none that is part of a phrase
// of list, as in "do it".
func withoutFillers(words []string, list map[string]bool) []string {
	var out []string
	for len(words) > 0 {
		n := max(phrase(words, list), phrase(words, courtesies))
		if n > 0 || !fillers[words[0]] {
			n = max(n, 1)
			out = append(out, words[:n]...)
		}
		words = words[max(n, 1):]
	}
	return out
}

// names reports a message that is word (yes or no) and the code, with nothing
// else but what the grammar of a plain answer holds: courtesies and thanks do
// not take it back, but a condition, a question, a name or a number does.
func names(word, code, text string) bool {
	if code == "" || strings.ContainsAny(text, "?¿؟\"'`“”„‘’«»") || hasOddSign(text) {
		return false // a question, somebody's words, or a sign that takes it back
	}
	from, to, ok := codeSpan(text, map[string]bool{strings.ToLower(code): true})
	if !ok {
		return false
	}
	rest := text[:from] + " " + text[to:]
	if _, _, again := codeSpan(rest, map[string]bool{strings.ToLower(code): true}); again {
		return false
	}
	if word == "yes" {
		return plainYes(rest, withoutFillers(spoken(rest), yesWords))
	}
	words := withoutFillers(spoken(rest), refusals)
	no := false
	for i := 0; i < len(words); {
		n := phrase(words[i:], refusals)
		no = no || n > 0
		if n = max(n, phrase(words[i:], courtesies)); n == 0 {
			return false
		}
		i += n
	}
	return no
}

// noteIn is what the operator wrote with their no, "" for a no alone.
func noteIn(own string) string {
	words := spoken(own)
	for i := 0; i < len(words); {
		n := max(phrase(words[i:], refusals), phrase(words[i:], courtesies))
		if n == 0 && words[i] != "it" {
			return clipRunes(own, 1000)
		}
		i += max(n, 1)
	}
	return ""
}

// senderUnproven is why a turn that the chat makes the operator's may not
// decide an approval, "" when it may. While KARMAX_PEOPLE leaves it to the chat
// who speaks, only a direct chat says who wrote: anybody in a group can.
func (rt *KarmaxRuntime) senderUnproven(evt bus.Event) string {
	if evt.Kind != bus.EventCommsMessage {
		return ""
	}
	in, _ := comms.InboundFromEvent(evt)
	if in.Revision.Kind != comms.RevisionNew {
		return "an edited or deleted message decides no approval; it takes a new one"
	}
	if rt.people.Mode() != identity.ModeOn && in.Audience != comms.AudienceDM {
		return "the answer came in a chat that is not known to be a direct one, so it does not show who wrote. It counts in the operator's direct chat with KARMAX, in the app, or with KARMAX_PEOPLE=on"
	}
	return ""
}

// looksLike is the letter or digit of a code that r is read as, in lower case;
// 0 for a rune that is in no word.
func looksLike(r rune) rune {
	switch {
	case r >= 0x1F150 && r <= 0x1F169:
		return r - 0x1F150 + 'a'
	case r >= 0x1F170 && r <= 0x1F189:
		return r - 0x1F170 + 'a'
	case r >= 0x1F1E6 && r <= 0x1F1FF:
		return r - 0x1F1E6 + 'a'
	case notInWord(r):
		return 0
	}
	r, _ = utf8.DecodeRuneInString(norm.NFD.String(string(unicode.ToLower(r)))) // without its accent
	if i := slices.Index(lookalikes, r); i >= 0 {
		return latin[i]
	}
	return r
}

// Letters of other alphabets that look like those of a code, as a capital or
// not, and what they look like.
var (
	lookalikes = []rune("авекмнрстухѕјԛԝіαβεζηικμνρτυχϲϳзбч")
	latin      = []rune("abekmhpctyxsjqwiabezhikmnptyxcj364")
)

// codeSpan is a run of text that is read as one of codes, though it be written
// with gaps, signs or strokes in it, or with letters that only look the same;
// ok is false when there is none. The run is whole words.
func codeSpan(text string, codes map[string]bool) (from, to int, ok bool) {
	return codeSpanIn(text, codes, false)
}

// codeLetter is a letter or digit of a text as a code is read.
type codeLetter struct {
	r        rune
	from, to int
	starts   bool // a word
}

func lettersOf(text string) []codeLetter {
	var letters []codeLetter
	gap := true
	for i, r := range text {
		if unicode.IsMark(r) {
			continue // a stroke through a letter
		}
		l := looksLike(r)
		if l != 0 {
			letters = append(letters, codeLetter{l, i, i + utf8.RuneLen(r), gap})
		}
		gap = l == 0
	}
	return letters
}

// codeSpanIn is codeSpan; anywhere finds a code also inside a longer word.
func codeSpanIn(text string, codes map[string]bool, anywhere bool) (from, to int, ok bool) {
	letters := lettersOf(text)
	for i, first := range letters {
		if !first.starts && !anywhere {
			continue
		}
		read := ""
		for j := i; j < len(letters) && len(read) < codeLength; j++ {
			read += string(letters[j].r)
			if codes[read] && (anywhere || j+1 == len(letters) || letters[j+1].starts) {
				return first.from, letters[j].to, true
			}
		}
	}
	return 0, 0, false
}
