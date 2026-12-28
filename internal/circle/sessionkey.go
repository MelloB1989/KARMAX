package circle

import (
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
)

// forMark is in the key of a session that answers somebody other than the
// operator while memory is told by who asks (KARMAX_MEMORY_SCOPES=on).
const forMark = "#for:"

// nobody stands in a key for a turn of nobody known. No conversation's key is
// without a colon.
const nobody = "nobody"

// SessionKeyFor is the key of the session under key that answers who. What a
// turn was told stays in the conversation its session goes on with, so turns of
// different rights never share one: the operator's has the key as it is, a
// chat's has its conversation in it, and one is for nobody known.
func SessionKeyFor(key string, who memory.Asker) string {
	if who.Operator {
		return key
	}
	mark := forMark + nobody
	if who.Conversation != "" {
		mark = forMark + who.Conversation
	}
	if base, _ := SessionKeyOf(key); key == base+mark {
		return key // its own, by its whole name
	}
	return key + mark
}

// SessionKeyOf is key without whom its session answers, and whether that is
// anybody but the operator.
func SessionKeyOf(key string) (base string, others bool) {
	base, _, others = strings.Cut(key, forMark)
	return base, others
}
