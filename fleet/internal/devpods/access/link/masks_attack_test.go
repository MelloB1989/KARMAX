package link

// Attacker (P4, docs/DEVPODS.md, PLAN.md S5/S6). Adversarial encodings of a
// handed-over value that agent-09's forms() does NOT already cover, to see what
// slips the masker and to judge, for each, whether it matters for the promise
// "nothing handed over is stored outside the devpod". These tests LOG a verdict
// table and do not fail: a slip here is a candidate finding to weigh, not a
// regression. The masker's own forms() (url, path, base64 ±1±2, basic, JSON \n,
// split) are already proven by masks_test.go and are not repeated.

import (
	"encoding/base32"
	"encoding/hex"
	"strings"
	"testing"
)

// masked says whether apply removed every 12-byte core window of form.
func masked(m *masks, form string) (int, bool) {
	out, _, found := m.apply("before "+form+" after", true)
	leaked := false
	for i := 0; i+12 <= len(form); i++ {
		if strings.Contains(out, form[i:i+12]) {
			leaked = true
			break
		}
	}
	return found, !leaked && found > 0
}

func reverse(s string) string {
	b := []byte(s)
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	return string(b)
}

// spread puts sep between every byte of v (a value broken "at every position").
func spread(v, sep string) string {
	parts := make([]string, 0, len(v))
	for i := 0; i < len(v); i++ {
		parts = append(parts, v[i:i+1])
	}
	return strings.Join(parts, sep)
}

// uEscape writes every byte of v as JSON's \u00XX.
func uEscape(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		b.WriteString("\\u00")
		const hexd = "0123456789abcdef"
		b.WriteByte(hexd[v[i]>>4])
		b.WriteByte(hexd[v[i]&15])
	}
	return b.String()
}

func TestAttackMaskEncodings(t *testing.T) {
	m := maskOf(token, secret)
	// Each: a way a tool inside the devpod could write the value into the
	// transcript/output. "matters" notes whether a real emitter would produce it.
	cases := []struct {
		name, form, matters string
	}{
		{"hex-lower", hex.EncodeToString([]byte(secret)), "YES if a tool hex-dumps a cred (xxd/hexdump/od of a key file)"},
		{"hex-upper", strings.ToUpper(hex.EncodeToString([]byte(secret))), "YES, same as hex-lower"},
		{"reversed", reverse(secret), "no realistic emitter reverses a secret"},
		{"base32", base32.StdEncoding.EncodeToString([]byte(secret)), "rare; some tools use base32"},
		{"full-\\u-escape", uEscape(secret), "only if an encoder \\u-escapes token chars; stdlib JSON does not"},
		{"spread-2nl", spread(secret, "\n\n"), "a value with >n+8 newlines inside it; heavy pretty-print only"},
		{"spread-2bs", spread(secret, "\\\\"), "a value with >n+8 backslashes inside it"},
	}
	t.Logf("%-16s %-7s %s", "encoding", "result", "matters?")
	for _, c := range cases {
		found, ok := masked(m, c.form)
		res := "LEAK"
		if ok {
			res = "masked"
		}
		t.Logf("%-16s %-7s (found=%d) %s", c.name, res, found, c.matters)
	}
}

// TestAttackMaskShortValue checks add() with a value shorter than a head: the
// [headLen]byte(v) conversion panics for len(v) < 8. If any handed-over value or
// a login secret can be that short, masking a value crashes the process.
func TestAttackMaskShortValue(t *testing.T) {
	for _, n := range []int{0, 1, 7, 8, 15, 16} {
		v := strings.Repeat("a", n)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Logf("add(len=%d) PANICS: %v  -> a value this short crashes masking", n, r)
				}
			}()
			maskOf(v)
			t.Logf("add(len=%d) ok", n)
		}()
	}
}
