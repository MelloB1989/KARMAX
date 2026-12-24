package workroute

import (
	"strings"
	"time"
)

// said is one earlier event with its words read back.
type said struct {
	event string // the work event id
	item  string
	from  string
	where string
	text  string
	at    time.Time
	// byID: the channel says it is this message, or this one's thread. Words
	// that look like a quote can be anybody's, or somebody's by hand.
	byID, thread bool
}

// quotePrefix is how the WhatsApp bridge writes a reply into the text:
// "[replying to: <quoted>] <reply>". It is only looked for when the adapter
// did not say which message was quoted.
const quotePrefix = "[replying to: "

// quotedIn is the one recent message text quotes, "" when there is none or
// more than one. The recent messages are tried against the text rather than
// the text cut up, because a quoted message may hold brackets of its own.
func quotedIn(text string, recent []said) string {
	if !quotes(text) {
		return ""
	}
	text = flat(text)
	best, longest, twice := "", 0, false
	for _, m := range recent {
		for _, own := range ownWords(m.text) {
			if own == "" || !strings.HasPrefix(text, quotePrefix+own+"]") || len(own) < longest {
				continue
			}
			if len(own) == longest && best != m.event {
				twice = true
				continue
			}
			best, longest, twice = m.event, len(own), false
		}
	}
	if twice {
		return ""
	}
	return best
}

func quotes(text string) bool { return strings.HasPrefix(flat(text), quotePrefix) }

// ownWords are what a later quote of a message may show: the message, or, when
// it was a reply itself, what follows the quote inside it.
func ownWords(text string) []string {
	text = flat(text)
	if !quotes(text) {
		return []string{text}
	}
	var out []string
	for i := 0; i < len(text); i++ {
		if text[i] == ']' {
			out = append(out, strings.TrimSpace(text[i+1:]))
		}
	}
	return out
}

func flat(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, " ]", "]")
}
