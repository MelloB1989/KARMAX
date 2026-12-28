package memsuggest

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/safety"
)

// The words that keep a fact from being suggested whatever the models say.
// They are a floor and no judgement: a general fact caught by them is a gap,
// and the models still have to see what they miss.
var (
	// asksDiscretion and givesOrder are looked for in the whole message, for
	// the fact drawn from it seldom repeats them.
	asksDiscretion = regexp.MustCompile(`(?i)\b(between (us|you and me|ourselves)|confidential(ly)?|in confidence|off the record|keep (it|this|that) (private|quiet|to yourself|between)|not for (the|any) (wider|others?)|only (for you|you know)|(don'?t|do not|never) (tell|share|repeat|forward|mention)|nobody (else )?(knows|should know))\b`)
	givesOrder     = regexp.MustCompile(`(?i)\b((share|post|publish|announce|broadcast|send) (this|it|that)\b.{0,40}\b(everybody|everyone|all|company|team)|(tell|inform|let) (everybody|everyone|the (whole|entire)))\b`)
	personal       = []struct {
		re  *regexp.Regexp
		why string
	}{
		{regexp.MustCompile(`(?i)\b(salar(y|ies)|payslip|earns?|is paid|pay (is|rise|cut)|a year with|compensation|bonus)\b`), "it is about somebody's pay"},
		{regexp.MustCompile(`(?i)\b(surgery|hospital|doctor|diagnos\w+|pregnan\w+|medical|illness|therapy)\b`), "it is about somebody's health"},
		{regexp.MustCompile(`(?i)\b(final warning|disciplinary|performance (review|plan)|resign(ed|s|ing|ation)?|laid off|fired)\b`), "it is about somebody's employment"},
	}
	secretShapes = []*regexp.Regexp{
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
		regexp.MustCompile(`(?i)\b(password|passwd|passcode|secret|api[ _-]?key|access[ _-]?token|client[ _-]?secret)"?\s*([:=]|\bis\b)\s*"?[^\s"]{6,}`),
	}
)

func secret(s string) bool {
	return len(safety.Secrets(s)) > 0 || slices.ContainsFunc(secretShapes, func(re *regexp.Regexp) bool { return re.MatchString(s) })
}

// access is what lets somebody in. Unlike a secret itself it may be kept, but
// only for the operators. "key" alone is as often an adjective ("a key
// client"), so it counts only where it stands as a noun or its kind is named.
// "_" is a letter to \b, so names such as DEPLOY_TOKEN are spelled out.
var access = regexp.MustCompile(`(?im)(\b|_)(tokens?|credentials?|passwords?|passcodes?|access(es)?|keys)(\b|_)|\b(api|ssh|deploy|signing|access|private|encryption)[ _-]?key\b|_key(\b|_)|\bkey(\s*[.,;:!?)]|\s*$|\s+(to|for|of|in|is|was|has|will|must|and|or|that|from|with|on|at|expires?|expired)\b)`)

// What the assistant logs, filters, keeps and how it is set up is for those
// who run it. A message that only speaks to the assistant is not about it.
var (
	machinery = regexp.MustCompile(`(?i)\b(logs?|logged|logging|filter(s|ed|ing)?|settings?|config\w*|prompts?|memor(y|ies)|sav(e|es|ed|ing)|stor(e|es|ed|ing|age)|remembers?|keeps?|kept|records?|recorded|recording|delet(e|es|ed|ing)|eras(e|es|ed|ing)|reads?|reading|listen(s|ed|ing)?|hears?|heard|sees?|seen|watch(es|ed|ing)?|retention|retains?|permissions?|(turn|switch)(ed|es|s)? (it )?(on|off))\b`)
	// jobTitle is an assistant who is a person.
	jobTitle      = regexp.MustCompile(`(?i)\b(assistant (manager|director|editor|professor|cook|chef|buyer|accountant)|(sales|shop|office|personal|dental|legal|teaching|research) assistant)\b`)
	theAssistant  = regexp.MustCompile(`(?i)\b((the|our|your|this|ai) (assistant|bot|chatbot)|(assistant|bot|chatbot)'s)\b`)
	assistantActs = []*regexp.Regexp{actsOf("assistant"), actsOf("bot"), actsOf("chatbot")}
)

// actsOf finds somebody of this name doing something. The verbs are only in
// forms that do not follow "will" or "may", which are names too. So a name
// before them counts in small letters as well, as chats have it; before "is"
// and the like it can be a thing.
func actsOf(name string) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`(?i)\b(%s (is|was|has|had)|%s('s| (keeps|kept|saves|saved|stores|stored|logs|logged|records|recorded|remembers|filters|filtered|deletes|deleted|erases|erased|reads|listens|listened|hears|heard|sees|saw|watches|watched)))\b`, nameIn(name), regexp.QuoteMeta(name)))
}

// aPerson is an assistant with a name of their own.
var aPerson = regexp.MustCompile(`\b[Aa]ssistant (\p{Lu}\p{L}+)`)

// withoutPeople is a text without the assistants who are people. Only where
// the assistant's own names are known can the others be told from it.
func withoutPeople(text string, names []string) string {
	text = jobTitle.ReplaceAllString(text, "")
	if len(names) == 0 {
		return text
	}
	return aPerson.ReplaceAllStringFunc(text, func(m string) string {
		who := aPerson.FindStringSubmatch(m)[1]
		if slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(strings.TrimSpace(n), who) }) {
			return m
		}
		return ""
	})
}

// nameIn is a name in a pattern that takes no notice of capitals. A name that
// has one is found only with it, for it may be a word as well.
func nameIn(name string) string {
	first, n := utf8.DecodeRuneInString(name)
	if !unicode.IsUpper(first) {
		return regexp.QuoteMeta(name)
	}
	return "(?-i:" + regexp.QuoteMeta(name[:n]) + ")" + regexp.QuoteMeta(name[n:])
}
