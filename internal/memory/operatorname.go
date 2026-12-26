package memory

import (
	"cmp"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// In a memory about one person, that person's name says nothing: it is in
// most notes, and a question that names them finds every note but the one
// that answers. A question is searched as the operator would ask it: "What
// music does Ravi like?" as "What music does I like?", "Ravi's dentist" as
// "my dentist". The names are the operator's configured name
// (KARMAX_OPERATOR_NAME, as identity.NameFromEnv reads it: memory cannot
// import identity), its first word, and KARMAX_OPERATOR_ALIASES, a comma
// separated list of other names they go by.
var (
	operatorNameMu  sync.Mutex
	operatorNameFor string
	operatorNameRe  *regexp.Regexp
)

// operatorNames are the names the operator goes by, longest first.
func operatorNames() []string {
	var name string
	for _, k := range []string{"KARMAX_OPERATOR_NAME", "KARMAX_LOOP_WA_MONITOR_OPERATOR_NAME"} {
		if name = strings.Join(strings.Fields(os.Getenv(k)), " "); name != "" {
			break
		}
	}
	var out []string
	add := func(n string) {
		if n = strings.Join(strings.Fields(n), " "); len([]rune(n)) >= 2 && !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, n) }) {
			out = append(out, n)
		}
	}
	if name != "" {
		add(name)
		first, _, _ := strings.Cut(name, " ")
		add(first)
	}
	for _, a := range strings.Split(os.Getenv("KARMAX_OPERATOR_ALIASES"), ",") {
		add(a)
	}
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return out
}

// asOperator is a question with the operator's names read as "I", and their
// possessive as "my". A question that is only about the name, "Who is Ravi
// Kumar?", is left as it is: without the name nothing would be left to find.
func asOperator(question string) string {
	names := operatorNames()
	if len(names) == 0 {
		return question
	}
	key := strings.Join(names, "\x00")
	operatorNameMu.Lock()
	if key != operatorNameFor {
		alts := make([]string, len(names))
		for i, n := range names {
			alts[i] = strings.ReplaceAll(regexp.QuoteMeta(n), " ", `\s+`)
		}
		operatorNameRe = regexp.MustCompile(`(?i)(^|[^\pL\pN])(` + strings.Join(alts, "|") + `)(['’]s)?([^\pL\pN]|$)`)
		operatorNameFor = key
	}
	re := operatorNameRe
	operatorNameMu.Unlock()
	// A match takes the character after the name, so a name right after
	// another ("Ravi Ravi") needs a second pass.
	out := question
	for range 2 {
		out = re.ReplaceAllStringFunc(out, func(m string) string {
			sub := re.FindStringSubmatch(m)
			if sub[3] != "" {
				return sub[1] + "my" + sub[4]
			}
			return sub[1] + "I" + sub[4]
		})
	}
	if len(findWords(out)) == 0 {
		return question
	}
	return out
}
