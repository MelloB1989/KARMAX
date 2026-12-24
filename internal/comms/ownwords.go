package comms

import "strings"

// quotedReply is how the WhatsApp bridge writes a reply into the text:
// "[replying to: <quoted>] <reply>".
const quotedReply = "[replying to: "

// OwnWords parts what the sender of a message wrote from what the message
// quotes: a reply's quoted message, and lines behind a quote mark. A quoted
// message may hold brackets of its own, so the quote is taken to end at the
// last one: own never has a word of the quoted text. sure is false when there
// was more than one, and own may be a part only.
func OwnWords(text string) (own, quoted string, sure bool) {
	text, sure = strings.TrimSpace(text), true
	if rest, is := strings.CutPrefix(text, quotedReply); is {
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
		if strings.HasPrefix(t, ">") || strings.HasPrefix(t, "&gt;") {
			quoted += "\n" + strings.TrimPrefix(strings.TrimPrefix(t, "&gt;"), ">")
			continue
		}
		mine = append(mine, t)
	}
	return strings.TrimSpace(strings.Join(mine, "\n")), strings.TrimSpace(quoted), sure
}
