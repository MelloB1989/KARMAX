package safety

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// The one filter for credentials in text KARMAX keeps or sends on: memory,
// live state, outboxes, packs, decision requests and searches. It masks the
// credential and keeps the sentence, so "the portal password is hunter42"
// still says that a portal password exists.
//
// It knows two things: values it was told (the daemon's own credentials), and
// shapes. A shape is a well-known key format, a credential in a URL, or a value
// given right after its name ("password: …"). Memory has to stay true, so a
// number or a name that may be ordinary is left alone: a masked postal code is
// a fact lost, and nobody would know. What only looks random is never masked;
// see MaybeSecret.

// Masked stands where a credential was.
const Masked = "[masked]"

// Filter masks credentials. Its methods are safe for concurrent use.
type Filter struct{ known *strings.Replacer }

// minKnown is the shortest value worth masking wherever it appears.
const minKnown = 12

// distinct reports a value no ordinary text would hold by chance: long, and
// not a word.
func distinct(v string) bool {
	return len(v) >= minKnown && strings.IndexFunc(v, func(r rune) bool { return !unicode.IsLetter(r) }) >= 0
}

// NewFilter is a filter that also masks these exact values.
func NewFilter(known ...string) *Filter {
	var values []string
	for _, v := range known {
		if distinct(v) {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return &Filter{}
	}
	// A Replacer takes the first pair that matches, so the longest goes first.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	pairs := make([]string, 0, 2*len(values))
	for _, v := range values {
		pairs = append(pairs, v, Masked)
	}
	return &Filter{known: strings.NewReplacer(pairs...)}
}

var ownFilter = sync.OnceValue(func() *Filter { return NewFilter(knownFromEnv(os.Environ())...) })

// Mask is text with every credential replaced by Masked, including the values
// in this process's environment.
func Mask(text string) string { return ownFilter().Mask(text) }

// Secrets names the kinds of credential in text, without quoting any.
func Secrets(text string) []string { return ownFilter().Secrets(text) }

func (f *Filter) Mask(text string) string {
	out, _ := f.apply(text)
	return out
}

func (f *Filter) Secrets(text string) []string {
	_, found := f.apply(text)
	return found
}

func (f *Filter) apply(text string) (string, []string) {
	var found []string
	if f.known != nil {
		if out := f.known.Replace(text); out != text {
			text, found = out, append(found, "known value")
		}
	}
	for _, r := range secretRules {
		if out := r.mask(text); out != text {
			text, found = out, append(found, r.class)
		}
	}
	return text, found
}

var envSecretName = regexp.MustCompile(`(?i)(?:TOKEN|SECRET|PASSWORD|PASSWD|(KEY|CREDENTIALS?))$`)

// knownFromEnv are the values of variables named like credentials. A "key" is
// as often the name of something, so its value has to look like one.
func knownFromEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		as := envSecretName.FindStringSubmatch(name)
		if as != nil && distinct(v) && !strings.ContainsAny(v, " \n") && !reference(v) && (as[1] == "" || random(v)) {
			out = append(out, v)
		}
	}
	return out
}

// secretRule masks group 1 of each match that ok approves, or the whole match
// when the expression has no group.
type secretRule struct {
	class string
	re    *regexp.Regexp
	ok    func(text string, from, to int) bool
}

func (r secretRule) mask(text string) string {
	var b strings.Builder
	last := 0
	for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
		from, to := m[0], m[1]
		if len(m) > 2 {
			from, to = m[2], m[3]
		}
		if from < 0 || strings.HasPrefix(text[from:], Masked) {
			continue
		}
		// Punctuation that ends the sentence is not part of the value.
		for to > from && strings.IndexByte(".,;:!?)}]", text[to-1]) >= 0 {
			to--
		}
		if to == from || r.ok != nil && !r.ok(text, from, to) {
			continue
		}
		b.WriteString(text[last:from] + Masked)
		last = to
	}
	return b.String() + text[last:]
}

const (
	passwordName = `(?:password|passwd|passphrase|passcode|pwd)`
	// keyName names a credential and nothing else; looseName may also name an
	// id, a coin or a plan.
	keyName   = `(?:api[ _-]?key|(?:secret[ _-]?)?access[ _-]?key|secret[ _-]?key|private[ _-]?key|signing[ _-]?key|encryption[ _-]?key|client[ _-]?secret|(?:auth|access|refresh|bearer|bot|session|api)[ _-]?token)`
	looseName = `(?:secret|token|credentials?|(?-i:[A-Z0-9]_KEY))`
	given     = quote + `?\s*(?:=>|=|:|\bis\b|\bwas\b)\s*` + quote + `?`
	// codeName is a code that lets somebody in once.
	codeName = `(?:otp|one[- ]time (?:code|password|pin|passcode)|(?:verification|login|2fa|two-factor|authentication) code)`
	quote    = "[\"'`]"
	value    = "([^\\s\"'`<>]+)"
	code     = `(\d{3}[ -]\d{3}|\d{4} \d{2,4}|\d{4,8})\b`
	verb     = `\s*(?:is|was|:|=)\s*`
)

func secretRe(s string) *regexp.Regexp { return regexp.MustCompile(s) }

var secretRules = []secretRule{
	{"private key", secretRe(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----|\z)`), nil},
	{"access token", secretRe(`\b(?:` + strings.Join([]string{
		`gh[pousr]_[A-Za-z0-9]{20,}`, `github_pat_\w{20,}`, `glpat-[\w-]{16,}`,
		`[srp]k_(?:live|test)_[A-Za-z0-9]{16,}`, `whsec_[\w+/=-]{16,}`,
		`xox[abeoprs]-[\w-]{10,}`, `xapp-[\w-]{10,}`,
		`AIza[\w-]{30,}`, `ya29\.[\w-]{16,}`, `1//0[\w-]{20,}`, `GOCSPX-[\w-]{16,}`,
		`do[opr]_v1_[a-f0-9]{32,}`, `SG\.[\w-]{16,}\.[\w-]{16,}`,
		`\d{8,10}:AA[\w-]{30,}`, `eyJ[\w-]{8,}\.eyJ[\w-]{8,}\.[\w-]*`,
	}, "|") + `)`), nil},
	// Prefixes that also start ordinary names.
	{"access token", secretRe(`\b(?:` + strings.Join([]string{
		`sk-[\w-]{16,}`, `glk?_[A-Za-z0-9_]{12,}`, `npm_[A-Za-z0-9]{20,}`, `hf_[A-Za-z0-9]{20,}`, `rpa_[A-Za-z0-9]{12,}`,
		`ntn_[A-Za-z0-9]{20,}`, `secret_[A-Za-z0-9]{20,}`, `tskey-[\w-]{12,}`,
	}, "|") + `)`), func(t string, from, to int) bool { return random(t[from:to]) }},
	{"AWS key id", secretRe(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), nil},
	{"URL credential", secretRe(`\b[a-z][a-z0-9+.-]*://[^\s/:@]*:([^\s/@]+)@`), func(t string, from, to int) bool { return !reference(t[from:to]) }},
	{"URL credential", secretRe(`(?i)[?&][\w.-]*(?:secret|password|passwd|signature|sig)=([^&\s#"'<>]{8,})`), nil},
	{"URL credential", secretRe(`(?i)[?&](?:[\w.-]*(?:token|api[_-]?key|credential)|key)=([^&\s#"'<>]{12,})`), func(t string, from, to int) bool { return random(t[from:to]) }},
	{"webhook URL", secretRe(`(?i)\bhttps://(?:hooks\.slack\.com/services/|(?:canary\.|ptb\.)?discord(?:app)?\.com/api/webhooks/)([\w/-]+)`), nil},
	{"authorization header", secretRe(`(?i)\b(?:bearer|basic)\s+([\w.~+/=-]{16,})`), func(t string, from, to int) bool { return random(t[from:to]) }},
	{"password", secretRe(`(?i)` + passwordName + quote + `?\s*(?:=>|=|:)\s*` + quote + `?` + value), func(t string, from, to int) bool {
		v := t[from:to]
		if to-from < 4 || reference(v) || saysNothing[strings.ToLower(v)] {
			return false
		}
		// A plain word with another after it is a sentence about the password.
		return valueLike(v) || !wordFollows(t[to:])
	}},
	{"password", secretRe(`(?i)\b` + passwordName + `\s+(?:is|was|are)\s+` + value), func(t string, from, to int) bool {
		return to-from >= 4 && !reference(t[from:to]) && valueLike(t[from:to])
	}},
	{"password", secretRe(`(?i)\b(?:` + passwordName + `|secret)\s+(?:is|was)\s+` + quote + "([^\"'`\\n]{4,})" + quote), nil},
	{"password", secretRe(`\b(?:[Pp]ass|[Pp]w|[Pp]swd)` + quote + `?\s*[:=]\s*` + quote + `?` + value), func(t string, from, to int) bool {
		// "pass" is also how a test ends, so the value needs a symbol.
		v := t[from:to]
		return len(v) >= 6 && !reference(v) && hasLetter(v) && strings.ContainsAny(v, "@#$%^&*!")
	}},
	{"named key", secretRe(`(?i)` + keyName + given + value), func(t string, from, to int) bool {
		return !reference(t[from:to]) && random(t[from:to])
	}},
	{"named key", secretRe(`(?i)` + looseName + given + value), func(t string, from, to int) bool {
		v := t[from:to]
		return !reference(v) && random(v) && !publicID.MatchString(v)
	}},
	{"one-time code", secretRe(`(?i)\b` + codeName + verb + quote + `?` + code), notADate},
	{"one-time code", secretRe(`(?i)\b(\d{4,8})\s+is\s+(?:your|the)\s+(?:[\w-]+\s+){0,2}` + codeName + `\b`), nil},
	// Six digits after "PIN" are a postal code as often, unless it says whose.
	{"PIN", secretRe(`(?i)\b(?:(?:upi|atm|card|debit|credit|sim|bank|banking|login)\s+pin|mpin)` + verb + quote + `?(\d{4,6})\b`), notADate},
	{"PIN", secretRe(`(?i)\bpin` + verb + quote + `?(\d{4})\b`), notADate},
	{"PIN", secretRe(`(?i)\b(?:cvv|cvc)` + verb + quote + `?(\d{3,4})\b`), notADate},
}

// notADate reports digits that stand alone, not the start of a date or a
// longer number.
func notADate(t string, _, to int) bool {
	return to+1 >= len(t) || !strings.ContainsRune("-/.,:", rune(t[to])) || t[to+1] < '0' || t[to+1] > '9'
}

// publicID is a UUID or a contract address: ids that people quote.
var publicID = regexp.MustCompile(`(?i)^(?:[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|0x[0-9a-f]{40})$`)

func wordFollows(rest string) bool {
	return len(rest) > 1 && rest[0] == ' ' && hasLetter(rest[1:2])
}

// randomRules are long strings no one would write by hand. An id made by a
// machine is one too.
var randomRules = []secretRule{
	{"long random string", secretRe(`[\w+-]{32,}={0,2}`), randomAt},
	{"long random string", secretRe(`[\w+/-]{40,}={0,2}`), func(t string, from, to int) bool {
		// Forty base64 characters exactly: an AWS secret key. Longer or shorter
		// text with slashes is a path.
		return to-from == 40 && strings.ContainsAny(t[from:to], "/+") && randomAt(t, from, to)
	}},
}

// MaybeSecret reports text that still holds a long random string once masked.
// It may be a credential and is as likely an id, so it is for a log line.
func MaybeSecret(text string) bool {
	text = Mask(text)
	for _, r := range randomRules {
		if r.mask(text) != text {
			return true
		}
	}
	return false
}

// random reports a value that is made up rather than written: letters and
// digits, changing between small letters, capitals and digits all along. A
// name changes only where a word or a number starts.
func random(v string) bool {
	if len(v) < 12 || !hasDigit(v) || !hasLetter(v) {
		return false
	}
	changes, n := 0, 0
	var was byte
	for i := range len(v) {
		is := classOf(v[i])
		if is == 0 {
			continue
		}
		if n > 0 && is != was {
			changes++
		}
		was, n = is, n+1
	}
	return changes*100 >= n*28
}

// classOf is 'a', 'A' or '0' for a small letter, a capital or a digit, else 0.
func classOf(c byte) byte {
	switch {
	case c >= 'a' && c <= 'z':
		return 'a'
	case c >= 'A' && c <= 'Z':
		return 'A'
	case c >= '0' && c <= '9':
		return '0'
	}
	return 0
}

// saysNothing are words that follow "password:" in ordinary writing.
var saysNothing = map[string]bool{
	"required": true, "optional": true, "expired": true, "changed": true, "reset": true, "none": true,
	"null": true, "true": true, "false": true, "unknown": true, "wrong": true, "missing": true, "incorrect": true,
	"invalid": true, "same": true, "stored": true, "needed": true, "ask": true, "asked": true, "string": true,
	"your": true, "their": true, "this": true, "that": true, "with": true, "from": true, "when": true, "must": true,
	"should": true, "will": true, "only": true, "shared": true, "sent": true, "rotated": true, "rotation": true,
}

// reference reports a value that points at a secret instead of being one: a
// path, a URL, a shell variable or the name of an environment variable.
func reference(v string) bool {
	if strings.Contains(v, "://") || strings.ContainsAny(v[:1], "/~$.{<%") {
		return true
	}
	return strings.Contains(v, "_") && !hasDigit(v) && v == strings.ToUpper(v)
}

// valueLike tells a value from the next word of a sentence: it has a digit or
// a symbol inside it, or a capital after a small letter. A date is a word.
func valueLike(v string) bool {
	if dateRe.MatchString(v) {
		return false
	}
	return strings.ContainsAny(v, "0123456789!@#$%^&*+=?_") || camelRe.MatchString(v)
}

var (
	dateRe  = regexp.MustCompile(`^\d{1,4}[-/.]\d{1,2}[-/.]\d{1,4}`)
	camelRe = regexp.MustCompile(`[a-z][A-Z]`)
	idRe    = regexp.MustCompile(`(?i)(?:\b|_)ids?["'` + "`" + `]?\s*(?:is|was|:|=|#)?\s*["'` + "`" + `]?$`)
)

func hasDigit(s string) bool { return strings.ContainsAny(s, "0123456789") }
func hasLetter(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r|0x20 >= 'a' && r|0x20 <= 'z' }) >= 0
}

// randomAt reports a run of characters no one would write by hand and that
// nothing around it explains: not part of a URL, a path or an address, not
// called an id, and not a hash, which has no capitals beside small letters.
func randomAt(t string, from, to int) bool {
	start, end := from, to
	for start > 0 && !strings.ContainsRune(" \t\n\"'`<>()", rune(t[start-1])) {
		start--
	}
	for end < len(t) && !strings.ContainsRune(" \t\n\"'`<>()", rune(t[end])) {
		end++
	}
	around := t[start:from] + " " + t[to:end]
	if strings.ContainsAny(around, "/@") || idRe.MatchString(t[max(0, start-20):start]) {
		return false
	}
	// Written names change between small letters, capitals and digits at the
	// start of each word; a random string changes at most characters.
	var lower, upper, digit, changes, run, longest int
	var was byte
	for i := from; i < to; i++ {
		is := classOf(t[i])
		switch is {
		case 'a':
			lower++
		case 'A':
			upper++
		case '0':
			digit++
		default:
			run = 0
			continue
		}
		if is != was {
			changes++
		}
		was, run = is, run+1
		longest = max(longest, run)
	}
	return lower > 0 && upper > 0 && digit > 1 && longest >= 13 && changes*10 >= (to-from)*4
}
