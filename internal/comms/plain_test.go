package comms

import "testing"

func TestPlainIsWhatIsRead(t *testing.T) {
	for in, want := range map[string]string{
		"yes 72\u200b2JT":             "yes 722JT",
		"yes 72\u00ad2\u2060J\ufeffT": "yes 722JT",
		"yes 72\u31642\u034fJT":       "yes 722JT", // a filler that counts as a letter, a joiner that counts as a mark
		"ｙｅｓ　７２２ＪＴ":                   "yes 722JT",
		"𝐲𝐞𝐬 ７２２ⒿⓉ":                   "yes 722JT",
		"a\u202eb\u202c\u2066c\u2069": "abc",
		"a\r\nb\rc\u2028d\u0085e\tf":  "a\nb\nc\nd\ne\tf",
		"हाँ, ठीक है — Grüße 🙂":       "हाँ, ठीक है — Grüße 🙂",
		"\x00\x1b[1mhi":               "[1mhi",
	} {
		if got := Plain(in); got != want || Plain(got) != got {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
