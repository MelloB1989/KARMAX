package runtime

import (
	"regexp"
	"strings"

	"github.com/MelloB1989/karmax/internal/agent"
)

// maxTitle bounds a request task's title, in characters.
const maxTitle = 120

// requestTitle names a request in task lists: the requester's own words, on
// one line. A workflow's ask with nobody's words behind it is named after the
// workflow: its prompt opens with instructions that are the same every time.
func requestTitle(req *agent.Request) string {
	words := req.Asked
	if strings.TrimSpace(words) == "" {
		if req.Loop != "" {
			return "Work for the " + req.Loop + " workflow"
		}
		words = req.Text
	}
	// Masked before it is cut: half a key no longer looks like one.
	return clipRunes(maskSecrets(strings.Join(strings.Fields(words), " ")), maxTitle)
}

const maskedSecret = "[secret]"

// A title is shown in lists, notifications and prompts, far from the message
// it came from, so what looks like a credential stays out of it.
var titleSecrets = []struct {
	re   *regexp.Regexp
	with string
}{
	// user:password@host
	{regexp.MustCompile(`(://[^\s/:@]+:)[^\s/@]+@`), "${1}" + maskedSecret + "@"},
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`), "${1} " + maskedSecret},
	// Named and then given: "password is …", "api_key=…".
	{regexp.MustCompile(`(?i)\b(pass(?:word|wd|code|phrase)|api[ _-]?key|secret(?:[ _-]?key)?|(?:access|auth|refresh)[ _-]?token|token|private key|credentials?|cvv|pin|otp|(?:verification|one[- ]time) (?:code|password))` +
		`(\s*[:=]\s*|\s+(?:is|was)\s+)["'` + "`" + `]?[^\s"'` + "`" + `]{3,}`), "${1}${2}" + maskedSecret},
	{regexp.MustCompile(`(?i)\b(otp|pin|cvv|passcode|code)\s+\d{3,8}\b`), "${1} " + maskedSecret},
	// Well-known key shapes.
	{regexp.MustCompile(`\b(?:sk-|gh[pousr]_|github_pat_|AKIA|ASIA|xox[abeprs]-|ya29\.|AIza|eyJ)[A-Za-z0-9._-]{10,}`), maskedSecret},
}

// longToken is a run long enough to be a key. A word or a path is not one, so
// it must mix letters and digits.
var longToken = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)

func maskSecrets(s string) string {
	for _, p := range titleSecrets {
		s = p.re.ReplaceAllString(s, p.with)
	}
	return longToken.ReplaceAllStringFunc(s, func(tok string) string {
		if strings.ContainsAny(tok, "0123456789") && strings.IndexFunc(tok, func(r rune) bool { return r > '9' && r != '_' }) >= 0 {
			return maskedSecret
		}
		return tok
	})
}
