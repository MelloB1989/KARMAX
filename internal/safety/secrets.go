package safety

import (
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

// The one filter for credentials in text KARMAX keeps or sends on: memory,
// live state, outboxes, packs, decision requests and searches. It masks the
// credential and keeps the sentence.
//
// What it changes cannot be brought back, and a masked fact is a fact lost
// that nobody knows of. So it changes only what is a secret by its own form: a
// well-known key format, a private key, the password in a URL, a webhook URL,
// or a value of the daemon's own environment. The words around a value
// ("password: …") only say where to look: such a value is masked when it is
// strong in itself, which no word, number, date or name is. Anything weaker is
// left as it is and named by Suspected, for a log line.

// Masked stands where a credential was.
const Masked = "[masked]"

// Filter masks credentials. Its methods are safe for concurrent use.
type Filter struct{ known *strings.Replacer }

// NewFilter is a filter that also masks these exact values, those of them that
// no ordinary text would hold by chance.
func NewFilter(known ...string) *Filter {
	var values []string
	for _, v := range known {
		if made(v, 16) {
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

// Suspected names, once for each place, what may be a credential in text and
// is not masked because its value could as well be ordinary.
func Suspected(text string) []string {
	text = Mask(text)
	var found []string
	for _, r := range secretRules {
		if !r.named {
			continue
		}
		r.each(text, func(from, to int) {
			if v := text[from:to]; len(v) >= 3 && !notSecret(v) && strings.ContainsAny(v, "0123456789"+symbols) {
				found = append(found, r.class)
			}
		})
	}
	for _, r := range randomRules {
		r.each(text, func(from, to int) {
			if r.ok(text, from, to) {
				found = append(found, r.class)
			}
		})
	}
	return found
}

var envSecretName = regexp.MustCompile(`(?i)(?:TOKEN|SECRET|PASSWORD|PASSWD|KEY|CREDENTIALS?)$`)

// knownFromEnv are the values of variables named like credentials.
func knownFromEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		if envSecretName.MatchString(name) && !strings.ContainsAny(v, " \n") && !notSecret(v) {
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
	// named: the rule goes by the words around the value.
	named bool
}

// each calls do with the place of every value the rule matches.
func (r secretRule) each(text string, do func(from, to int)) {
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
		if to > from {
			do(from, to)
		}
	}
}

func (r secretRule) mask(text string) string {
	var b strings.Builder
	last := 0
	r.each(text, func(from, to int) {
		if r.ok == nil || r.ok(text, from, to) {
			b.WriteString(text[last:from] + Masked)
			last = to
		}
	})
	return b.String() + text[last:]
}

const (
	passwordName = `(?:password|passwd|passphrase|passcode|pwd)`
	// keyName names a credential and nothing else; looseName may also name an
	// id, a coin or a plan.
	keyName   = `(?:api[ _-]?key|(?:secret[ _-]?)?access[ _-]?key|secret[ _-]?key|private[ _-]?key|signing[ _-]?key|encryption[ _-]?key|account[ _-]?key|client[ _-]?secret|(?:auth|access|refresh|bearer|bot|session|api)[ _-]?token)`
	looseName = `(?:secret|token|credentials?|(?-i:[A-Z0-9]_KEY))`
	given     = quote + `?\s*(?:=>|=|:|\bis\b|\bwas\b)\s*` + quote + `?`
	quote     = "[\"'`]"
	value     = "([^\\s\"'`<>]+)"
	digits    = quote + `?(\d{3}[ -]\d{3}|\d{3,8})\b`
	codeName  = `(?:otp|one[- ]time (?:code|password|pin|passcode)|(?:verification|login|2fa|two-factor|authentication) code)`
	pinName   = `(?:pin|mpin|cvv|cvc)`
)

func secretRe(s string) *regexp.Regexp { return regexp.MustCompile(s) }

func prefixed(forms ...string) *regexp.Regexp {
	return secretRe(`\b(?:` + strings.Join(forms, "|") + `)`)
}

// madeOf is a rule's ok for a value that was made up rather than written.
func madeOf(run int) func(string, int, int) bool {
	return func(t string, from, to int) bool { return !notSecret(t[from:to]) && made(t[from:to], run) }
}

// mixedOf is madeOf for a place where an id or a hash may stand as well.
func mixedOf(run int) func(string, int, int) bool {
	return func(t string, from, to int) bool { return !notSecret(t[from:to]) && mixed(t[from:to], run) }
}

var secretRules = []secretRule{
	// Secrets by their own form.
	{class: "private key", re: secretRe(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----|\z)`)},
	{class: "access token", re: prefixed(`eyJ[\w-]{8,}\.eyJ[\w-]{8,}\.[\w-]*`)},
	{class: "access token", ok: madeOf(12), re: prefixed(
		`gh[pousr]_[A-Za-z0-9]{20,}`, `github_pat_\w{20,}`, `glpat-[\w-]{16,}`,
		`[srp]k_(?:live|test)_[A-Za-z0-9]{16,}`, `whsec_[\w+/=-]{16,}`,
		`xox[abeoprs]-[\w-]{10,}`, `xapp-[\w-]{10,}`,
		`AIza[\w-]{30,}`, `ya29\.[\w-]{16,}`, `1//0[\w-]{20,}`, `GOCSPX-[\w-]{16,}`,
		`do[opr]_v1_[a-f0-9]{32,}`, `SG\.[\w-]{16,}\.[\w-]{16,}`, `\d{8,10}:AA[\w-]{30,}`,
		`sk-[\w-]{16,}`, `glk?_[A-Za-z0-9_]{12,}`, `npm_[A-Za-z0-9]{20,}`, `hf_[A-Za-z0-9]{20,}`, `rpa_[A-Za-z0-9]{12,}`,
		`ntn_[A-Za-z0-9]{20,}`, `secret_[A-Za-z0-9]{20,}`, `tskey-[\w-]{12,}`,
		`shp(?:at|ca|pa|ss)_[a-fA-F0-9]{32}`, `pypi-[\w-]{40,}`, `hv[sbr]\.[\w-]{24,}`,
		`dckr_pat_[\w-]{20,}`, `lin_api_[A-Za-z0-9]{32,}`, `PMAK-[a-f0-9]{24}-[a-f0-9]{32,}`, `glsa_\w{32,}`,
		`gsk_[A-Za-z0-9]{32,}`, `figd_[\w-]{32,}`, `sq0(?:atp|csp)-[\w-]{22,}`, `dapi[a-f0-9]{32}`)},
	{class: "AWS key id", re: secretRe(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{class: "webhook URL", ok: madeOf(12), re: secretRe(`(?i)\bhttps://(?:hooks\.slack\.com/services/|(?:canary\.|ptb\.)?discord(?:app)?\.com/api/webhooks/)([\w/-]+)`)},
	{class: "URL credential", ok: urlPassword, re: secretRe(`\b[a-z][a-z0-9+.-]*://[^\s/:@]*:([^\s/@]+)@`)},

	// Values the words around them call a secret.
	{class: "URL credential", named: true, ok: madeOf(16),
		re: secretRe(`(?i)[?&](?:[\w.-]*(?:secret|password|passwd|signature|access_token|auth_token|api[_-]?key)|sig)=([^&\s#"'<>]+)`)},
	{class: "URL credential", named: true, ok: opaqueKey, re: secretRe(`(?i)[?&](?:[\w.-]*token|key)=([^&\s#"'<>]+)`)},
	{class: "authorization header", named: true, ok: madeOf(16), re: secretRe(`(?i)\b(?:bearer|basic)\s+([\w.~+/=-]{16,})`)},
	{class: "password", named: true, ok: strongPassword, re: secretRe(`(?i)` + passwordName + given + value)},
	{class: "password", named: true, ok: strongPassword, re: secretRe(`\b(?:[Pp]ass|[Pp]w|[Pp]swd)` + quote + `?\s*[:=]\s*` + quote + `?` + value)},
	{class: "named key", named: true, ok: madeOf(16), re: secretRe(`(?i)` + keyName + given + value)},
	{class: "named key", named: true, ok: opaqueKey, re: secretRe(`(?i)` + looseName + given + value)},
	// Digits alone are never strong, so these only tell.
	{class: "one-time code", named: true, ok: never, re: secretRe(`(?i)\b` + codeName + given + digits)},
	{class: "PIN", named: true, ok: never, re: secretRe(`(?i)\b` + pinName + given + digits)},
}

func never(string, int, int) bool { return false }

// urlPassword approves what stands between the user and the host of a URL,
// unless it is a port, the version of an image or a stand-in.
func urlPassword(t string, from, to int) bool {
	v := t[from:to]
	return hasLetter(v) && !notSecret(v) && !standIn.MatchString(v) && !hashRe.MatchString(t[min(to+1, len(t)):])
}

var standIn = regexp.MustCompile(`(?i)^(?:pass|passwd|password|pwd|secret|token|x-oauth-basic|x+|\*+|\.+)$`)

// opaqueKey approves a random value of a key or token, unless its name says it
// is a place in a list, a file or something public.
func opaqueKey(t string, from, to int) bool {
	return mixedOf(16)(t, from, to) && !openName.MatchString(t[max(0, from-40):from])
}

var openName = regexp.MustCompile(`(?i)(?:page|sync|next|continuation|cursor|file|folder|doc|sheet|cache|sort|dedupe|idempotency|primary|partition|public|publishable)[ _-]?(?:[a-z]+[ _-])?(?:token|key)["'` + "`" + `]?\s*(?:=>|=|:|is|was)?\s*["'` + "`" + `]?$`)

// symbols are those that passwords have and names, dates, sums and ranges
// do not.
const symbols = "!@#$^&*"

// strongPassword approves a value of letters, digits and a symbol, or a random
// one. In a query string it ends where the next parameter starts.
func strongPassword(t string, from, to int) bool {
	v := t[from:to]
	if notSecret(v) || nextParam.MatchString(v) {
		return false
	}
	return len(v) >= 10 && hasLetter(v) && hasDigit(v) && strings.ContainsAny(v, symbols) || mixed(v, 12) || made(v, 16)
}

var nextParam = regexp.MustCompile(`&[\w.-]+=`)

// notSecret reports a value that cannot be a credential whatever stands before
// it: something that points at one (a path, a URL, a shell variable, the name
// of an environment variable, a call), a hash, a UUID, a contract address, a
// mail address, a mention or a package with its version.
func notSecret(v string) bool {
	if v == "" || strings.Contains(v, "://") || strings.ContainsAny(v[:1], "/~$.{<%([") || strings.ContainsAny(v, "(){}") {
		return true
	}
	if strings.Contains(v, "_") && !hasDigit(v) && v == strings.ToUpper(v) {
		return true
	}
	return hashRe.MatchString(v) || ordinaryRe.MatchString(v)
}

var (
	hashRe     = regexp.MustCompile(`(?i)^(?:sha-?\d+|md5)[:=$-]`)
	ordinaryRe = regexp.MustCompile(`(?i)^(?:[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|0x[0-9a-f]{40}` +
		`|[\w.+-]+@[\w-]+(?:\.[\w-]+)+|[@#][\w.-]+|[\w@./-]+@[~^]?v?\d+(?:\.\d+)+[\w.+-]*)$`)
)

// randomRules are long strings no one would write by hand. An id made by a
// machine is one too.
var randomRules = []secretRule{
	{class: "long random string", re: secretRe(`[\w+-]{32,}={0,2}`), ok: randomAt},
	{class: "long random string", re: secretRe(`[\w+/-]{40,}={0,2}`), ok: func(t string, from, to int) bool {
		// Forty base64 characters exactly: an AWS secret key. Longer or shorter
		// text with slashes is a path.
		return to-from == 40 && strings.ContainsAny(t[from:to], "/+") && randomAt(t, from, to)
	}},
}

// made reports a value that holds at least run letters and digits in a row
// that were made up rather than written, hexadecimal included.
func made(v string, run int) bool {
	return mixed(v, run) || slices.ContainsFunc(runs(v, max(run, 20)), hexadecimal)
}

// mixed is made for small letters, capitals and digits together: a hash or an
// id in one case does not count. Written text changes between them only where a
// word or a number starts.
func mixed(v string, run int) bool {
	all := runs(v, run)
	if base64Re.MatchString(v) {
		// The few symbols of base64 break up a key without making it words.
		if joined := strings.Join(runs(v, 1), ""); (len(v)-len(joined))*10 <= len(v) {
			all = append(all, joined)
		}
	}
	return slices.ContainsFunc(all, func(s string) bool {
		var small, capital, digit bool
		for i := range len(s) {
			small, capital, digit = small || classOf(s[i]) == 'a', capital || classOf(s[i]) == 'A', digit || classOf(s[i]) == '0'
		}
		return small && capital && digit && len(wordRe.FindAllString(s, -1))*100 >= len(s)*38
	})
}

func hexadecimal(s string) bool {
	return hexRe.MatchString(s) && hasLetter(s) && len(wordRe.FindAllString(s, -1))*100 >= len(s)*28
}

var (
	base64Re = regexp.MustCompile(`^[\w+/-]{32,}={0,2}$`)
	hexRe    = regexp.MustCompile(`^(?:0x|dapi)?(?:[0-9a-f]+|[0-9A-F]+)$`)
	wordRe   = regexp.MustCompile(`[A-Z]?[a-z]+|[A-Z]+|[0-9]+`)
)

// runs are the stretches of n letters and digits or more in v.
func runs(v string, n int) []string {
	return slices.DeleteFunc(strings.FieldsFunc(v, func(r rune) bool { return r > 'z' || classOf(byte(r)) == 0 }),
		func(s string) bool { return len(s) < n })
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

var idRe = regexp.MustCompile(`(?i)(?:\b|_)ids?["'` + "`" + `]?\s*(?:is|was|:|=|#)?\s*["'` + "`" + `]?$`)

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
