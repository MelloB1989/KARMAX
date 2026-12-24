package safety

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"
)

// MaskForSending is Mask for a request that leaves this machine and is kept by
// nobody here: it also masks what Suspected names, and every value the words
// around it call a secret, however weak. A word too many lost there costs
// nothing; a password sent cannot be called back.
func MaskForSending(text string) string {
	text = spacedSecret.mask(Mask(text)) // before the rules that stop at a space
	for _, r := range secretRules {
		if r.named {
			r.ok = func(t string, from, to int) bool { return to-from >= 3 }
			text = r.mask(text)
		}
	}
	for _, r := range slices.Concat(commandRules, sendingRules) {
		text = r.mask(text)
	}
	for _, r := range randomRules {
		text = r.mask(text)
	}
	return longRun.ReplaceAllStringFunc(text, func(s string) string {
		if hasDigit(s) && hasLetter(s) {
			return Masked
		}
		return s
	})
}

// htpasswdFlags are options of htpasswd, some with a number after them.
const htpasswdFlags = `(?:-\S+\s+(?:\d+\s+)?)*?`

var (
	longRun = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
	// secretKey is the name of a field or a variable that holds a secret.
	secretKey = regexp.MustCompile(`(?i)(?:passw(?:or)?d|passphrase|passcode|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|signing[_-]?key|credentials?|authorization|cookie|otp|cvv)$`)
	// password: "with spaces in it"
	spacedSecret = secretRule{re: secretRe(`(?i)(?:passw(?:or)?d|passphrase|passcode|pwd|secret)["']?\s*(?:=>|=|:|is)?\s*["“]([^"”\n]{3,})["”]`)}
	// commandRules find what is given to a command as a password, however plain
	// it looks.
	commandRules = []secretRule{
		// PGPASSWORD=… pg_dump, export KESTREL_TOKEN=…
		{re: secretRe(`\b(?:[A-Z][A-Z0-9_]*)?(?:PASSWORD|PASSWD|PASSPHRASE|PWD|SECRET|TOKEN|API_?KEY|ACCESS_KEY|SECRET_KEY|PRIVATE_KEY)=["']?([^\s"'` + "`" + `<>;|&]+)`)},
		// --password …, --api-key "…", -token=…
		{re: secretRe(`(?i)(?:^|\s)--?(?:[\w-]*[_-])?(?:passw(?:or)?d|passphrase|passcode|pwd|pass|secret|token|credentials?|api[_-]?key|access[_-]?key|private[_-]?key)(?:=|\s+)["'` + "`" + `]?([^\s"'` + "`" + `<>-][^\s"'` + "`" + `<>]*)`)},
		// curl -u name:… and its long names; mysql -p…
		{re: secretRe(`\bcurl\s(?:[^\n|;]*?\s)?(?:-[a-zA-Z]*[uU]|--(?:proxy-)?user)(?:=|\s*)["']?[^\s:"'/]*:([^\s"']+)`)},
		{re: secretRe(`(?i)\b(?:mysql|mariadb)[\w-]*\s(?:[^\n|;]*\s)?-p([^\s"']+)`)},
		{re: secretRe(`\bsshpass\s+-p\s*["']?([^\s"']+)`)},
		{re: secretRe(`\bredis-cli\s(?:[^\n|;]*?\s)?-a\s+["']?([^\s"']+)`)},
		{re: secretRe(`\b(?:docker|podman|nerdctl|buildah|skopeo|helm|oras|crane)\s(?:[^\n|;]*?\s)?login\s(?:[^\n|;]*?\s)?-p(?:=|\s*)["']?([^\s"']+)`)},
		// htpasswd -nb name …, htpasswd -bc file name …
		{re: secretRe(`\bhtpasswd\s+` + htpasswdFlags + `(?:-[a-zA-Z]*(?:n[a-zA-Z]*b|b[a-zA-Z]*n)[a-zA-Z]*|-n\s+` + htpasswdFlags + `-b|-b\s+` + htpasswdFlags + `-n)\s+` + htpasswdFlags + `[^\s-]\S*\s+["']?([^\s"']+)`)},
		{re: secretRe(`\bhtpasswd\s+` + htpasswdFlags + `-[a-mo-zA-Z]*b[a-mo-zA-Z]*\s+` + htpasswdFlags + `[^\s-]\S*\s+[^\s-]\S*\s+["']?([^\s"']+)`)},
		// Authorization: Bearer …, however short.
		{re: secretRe(`(?i)\bauthorization["']?\s*[:=]\s*["']?(?:bearer|basic|token|digest|apikey|key)\s+["']?([^\s"'<>]+)`)},
		{re: secretRe(`(?i)\bauthorization["']?\s*[:=]\s*["']?([^\s"'<>]*\d[^\s"'<>]*)`)},
		// The address of a Teams or Outlook hook.
		{re: secretRe(`(?i)\b(?:[\w-]+\.webhook\.office\.com|outlook\.office(?:365)?\.com)/webhook(?:b2)?/([^\s"'<>|)]+)`)},
	}
	sendingRules = []secretRule{
		// --password -x, --password=--x: a password may begin like an option.
		{re: secretRe(`(?i)(?:^|\s)--?(?:[\w-]*[_-])?(?:passw(?:or)?d|passphrase|passcode|pwd|pass|secret|token)=["'` + "`" + `]?(-[^\s"'` + "`" + `<>]+)`)},
		{re: secretRe(`(?i)(?:^|\s)--?(?:[\w-]*[_-])?(?:passw(?:or)?d|passphrase|passcode|pwd|pass|secret|token)\s+["'` + "`" + `]?(-[^\s"'` + "`" + `<>-][^\s"'` + "`" + `<>]*)`)},
		// DB_PASSWORD=…, AWS_SECRET_ACCESS_KEY: …, "client_secret": "…"
		{re: secretRe(`(?i)[\w.-]*(?:passw(?:or)?d|passphrase|passcode|pwd|secret|token|credential|api[_-]?key|access[_-]?key|private[_-]?key|signing[_-]?key)s?["'` + "`" + `]?\s*(?:=>|=|:)\s*["'` + "`" + `]?([^\s"'` + "`" + `<>]+)`)},
		// password - …, pass …
		{re: secretRe(`(?i)\b(?:passw(?:or)?d|passphrase|passcode|pwd|pass)\s+[-–—]\s+([^\s"'<>]+)`)},
		{re: secretRe(`(?i)\b(?:pass|pw|pwd)\s+([^\s"'<>]*\d[^\s"'<>]*)`)},
		// The number of a payment card.
		{re: secretRe(`\b(\d{4}(?:[ -]?\d{4}){2}[ -]?\d{1,7})\b`)},
		// The address of a hook is all it takes to post there.
		{re: secretRe(`(?i)\bhooks\.slack(?:-gov)?\.com/[a-z]+/([^\s"'<>|)]+)`)},
		{re: secretRe(`(?i)\bdiscord(?:app)?\.com/api/(?:v\d+/)?webhooks/([^\s"'<>|)]+)`)},
		{re: secretRe(`(?i)\b(?:chat\.googleapis\.com/\S*?[?&]|[?&])(?:key|token)=([^\s&"'<>|)]+)`)},
		{re: secretRe(`(?i)\b(\d{4,8})\s+is\s+(?:your|the|my)\b[^.\n]{0,30}\b(?:otp|code|pin|passcode)\b`)},
		{re: secretRe(`(?i)\b(?:otp|pin|cvv|passcode|code)\s+(\d{3,8})\b`)},
	}
)

// MaskCommands is Mask for text that is commands to run: whatever is given to
// one as a password goes too. What only points at one stays: $PGPASSWORD, a
// file, <your password>.
func MaskCommands(text string) string {
	text = Mask(text)
	for _, r := range commandRules {
		r.ok = func(t string, from, to int) bool { return !notSecret(t[from:to]) && !standIn.MatchString(t[from:to]) }
		text = r.mask(text)
	}
	return text
}

// MaskJSONForSending is MaskForSending for each text of a JSON document, and
// for whatever stands under a name that says it is a secret. Names stay. A
// document in which nothing is masked comes back as it was. In questions a name
// is only what the asker calls an answer, so there named is false.
func MaskJSONForSending(doc []byte, named bool) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, io.ErrUnexpectedEOF
	}
	changed := false
	mask := func(s string) string {
		out := MaskForSending(s)
		changed = changed || out != s
		return out
	}
	var walk func(v any, secret bool) any
	walk = func(v any, secret bool) any {
		switch v := v.(type) {
		case string:
			if secret && len(strings.TrimSpace(v)) >= 3 {
				changed = true
				return Masked
			}
			return mask(v)
		case json.Number:
			if secret {
				changed = true
				return Masked
			}
		case []any:
			for i := range v {
				v[i] = walk(v[i], secret)
			}
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k], secret || named && secretKey.MatchString(k))
			}
		}
		return v
	}
	if v = walk(v, false); !changed {
		return doc, nil
	}
	return json.Marshal(v)
}
