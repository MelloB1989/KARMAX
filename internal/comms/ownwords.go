package comms

import (
	"html"
	"regexp"
	"strings"
)

// quotedReply is how the WhatsApp bridge writes a reply into the text:
// "[replying to: <quoted>] <reply>".
var quotedReply = regexp.MustCompile(`(?i)^\[\s*replying\s+to\s*:\s*`)

// quoteMarks at the start of a line say that it is somebody else's.
const quoteMarks = ">›»❯❱⟩〉》≫|¦‖│┃║▌▍▎▏▐❘❙❚\"“”„‟‘‛‚«‹「『`"

// OwnWords parts what the sender of a message wrote from what the message
// quotes: a reply's quoted message, and lines behind a quote mark. Both are
// Plain. A quoted message may hold brackets of its own, so the quote is taken
// to end at the last one: own never has a word of the quoted text. sure is
// false when there was more than one, and own may be a part only.
func OwnWords(text string) (own, quoted string, sure bool) {
	text, sure = strings.TrimSpace(Plain(text)), true
	if start := quotedReply.FindString(text); start != "" {
		rest := text[len(start):]
		sure = strings.Count(rest, "]") == 1
		end := strings.LastIndex(rest, "]")
		if end < 0 {
			return "", rest, false
		}
		quoted, text = rest[:end], rest[end+1:]
	}
	var mine []string
	for line := range strings.Lines(text) {
		t := strings.TrimSpace(line)
		read := t
		if strings.HasPrefix(t, "&") { // a mark some channels escape
			read = strings.TrimSpace(Plain(html.UnescapeString(t)))
		}
		if said := strings.TrimLeft(read, quoteMarks+" "); said != read {
			quoted += "\n" + said
			continue
		}
		mine = append(mine, t)
	}
	return strings.TrimSpace(strings.Join(mine, "\n")), strings.TrimSpace(quoted), sure
}
