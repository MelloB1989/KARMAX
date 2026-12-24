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

// quoteOf is what a reply quotes, as the channel says it: the message's id,
// its words and who wrote them. The words are never the sender's own.
type quoteOf struct{ id, text, author string }

// altWords are a chat event's words found outside its text field. set: the
// text field was empty; none: no words were found anywhere.
type altWords struct {
	set, none          bool
	text, title, where string
}

// noText is what the question shows of a message without words, instead of
// the header a source writes around it.
const noText = "(no text: the message has no words, only an attachment, a card or nothing)"

// placeholderText is what the Google Chat source writes where a message has
// no text.
const placeholderText = "(no text: an attachment or card)"

// chatWords reads the words of a chat event whose text field is empty: the
// formatted text, what Slack says was said, the message in the summary, the
// text of cards and the names of attachments. Quoted words are not among them.
func chatWords(summary string, data map[string]any, str func(...string) string) altWords {
	var parts []string
	if t := first(str("formatted_text", "said"), summaryWords(summary)); t != "" {
		parts = append(parts, t)
	}
	if t := str("card_text"); t != "" {
		parts = append(parts, t)
	}
	if names := attachmentsOf(data["attachments"]); len(names) > 0 {
		parts = append(parts, "(attached: "+strings.Join(names, ", ")+")")
	}
	if len(parts) == 0 {
		return altWords{set: true, none: true}
	}
	return altWords{set: true, text: strings.Join(parts, "\n")}
}

// summaryWords is the message inside a Google Chat summary, between
// "Message:" and "Chat account:".
func summaryWords(summary string) string {
	_, rest, ok := strings.Cut(summary, "\nMessage:\n")
	if !ok {
		return ""
	}
	rest, _, _ = strings.Cut(rest, "\nChat account:")
	if rest = strings.TrimSpace(rest); rest == placeholderText {
		return ""
	}
	return rest
}

// attachmentsOf reads the attachments a source lists, each a name and a type,
// whether they come as written or as read back from JSON.
func attachmentsOf(v any) []string {
	var list []map[string]any
	switch v := v.(type) {
	case []map[string]any:
		list = v
	case []any:
		for _, a := range v {
			if m, ok := a.(map[string]any); ok {
				list = append(list, m)
			}
		}
	}
	var out []string
	for _, m := range list {
		name, _ := m["name"].(string)
		kind, _ := m["type"].(string)
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if kind = strings.TrimSpace(kind); kind != "" {
			name += " (" + kind + ")"
		}
		out = append(out, name)
	}
	return out
}
