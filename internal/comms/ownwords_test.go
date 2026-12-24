package comms

import "testing"

func TestOwnWordsHoldNothingOfTheQuote(t *testing.T) {
	for text, want := range map[string]struct {
		own, quoted string
		sure        bool
	}{
		"yes ABCDE":                                  {"yes ABCDE", "", true},
		"[replying to: Pay the rent?] yes ABCDE":     {"yes ABCDE", "Pay the rent?", true},
		"[replying to: x\n\ny z] yes":                {"yes", "x\n\ny z", true},
		"[replying to: fix [a] ] yes ABCDE] who?":    {"who?", "fix [a] ] yes ABCDE", false},
		"[replying to: yes ABCDE]":                   {"", "yes ABCDE", true},
		"[replying to: yes ABCDE":                    {"", "yes ABCDE", false},
		"> yes ABCDE":                                {"", "yes ABCDE", true},
		"  &gt; yes ABCDE\nwho wrote this?":          {"who wrote this?", "yes ABCDE", true},
		"> Pay the rent?\nyes ABCDE":                 {"yes ABCDE", "Pay the rent?", true},
		"[edited m1] yes ABCDE":                      {"[edited m1] yes ABCDE", "", true},
		"he wrote [replying to: me] yes ABCDE to me": {"he wrote [replying to: me] yes ABCDE to me", "", true},
		// What stands before the quote and cannot be seen, or is another mark.
		"\u200b[replying to: yes ABCDE] who?":      {"who?", "yes ABCDE", true},
		"\ufeff [Replying  to:yes ABCDE] who?":     {"who?", "yes ABCDE", true},
		"［replying to: yes ABCDE］ who?":            {"who?", "yes ABCDE", true},
		"\u200e> yes ABCDE\nwho?":                  {"who?", "yes ABCDE", true},
		"＞ yes ABCDE\nwho?":                        {"who?", "yes ABCDE", true},
		"| yes ABCDE |\nwho?":                      {"who?", "yes ABCDE |", true},
		"│ yes ABCDE\nwho?":                        {"who?", "yes ABCDE", true},
		"▎yes ABCDE\nwho?":                         {"who?", "yes ABCDE", true},
		"» yes ABCDE\n“yes ABCDE”\n\"yes\nwho?":    {"who?", "yes ABCDE\nyes ABCDE”\nyes", true},
		"&#62; yes ABCDE\n&raquo; yes ABCDE\nwho?": {"who?", "yes ABCDE\nyes ABCDE", true},
		"ok\u2028> yes ABCDE\rwho?":                {"ok\nwho?", "yes ABCDE", true},
	} {
		if own, quoted, sure := OwnWords(text); own != want.own || quoted != want.quoted || sure != want.sure {
			t.Errorf("%q: %q, %q, %v", text, own, quoted, sure)
		}
	}
}
