package safety

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strings"
)

// MaskForSending is Mask for a request that leaves this machine and is kept by
// nobody here: it also masks what Suspected names, and every value the words
// around it call a secret, however weak. A word too many lost there costs
// nothing; a password sent cannot be called back.
func MaskForSending(text string) string {
	text = Mask(text)
	for _, r := range secretRules {
		if r.named {
			r.ok = func(t string, from, to int) bool { return to-from >= 3 }
			text = r.mask(text)
		}
	}
	for _, r := range sendingRules {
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

var (
	longRun = regexp.MustCompile(`[A-Za-z0-9_-]{32,}`)
	// secretKey is the name of a field or a variable that holds a secret.
	secretKey    = regexp.MustCompile(`(?i)(?:passw(?:or)?d|passphrase|passcode|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|signing[_-]?key|credentials?|authorization|cookie|otp|cvv)$`)
	sendingRules = []secretRule{
		// DB_PASSWORD=…, AWS_SECRET_ACCESS_KEY: …, "client_secret": "…"
		{re: secretRe(`(?i)[\w.-]*(?:passw(?:or)?d|passphrase|passcode|pwd|secret|token|credential|api[_-]?key|access[_-]?key|private[_-]?key|signing[_-]?key)s?["'` + "`" + `]?\s*(?:=>|=|:)\s*["'` + "`" + `]?([^\s"'` + "`" + `<>]+)`)},
		{re: secretRe(`(?i)\b(?:otp|pin|cvv|passcode|code)\s+(\d{3,8})\b`)},
	}
)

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
