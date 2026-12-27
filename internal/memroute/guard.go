package memroute

import "regexp"

// guarded are words that keep a fact out of the shared section whatever a
// model says: a request for discretion, pay, health, and warnings to staff.
// They are a floor and no judgement. A general fact caught by them is a gap,
// which a person can close; the models still have to catch what they miss.
var guarded = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`(?i)\b(between (us|you and me)|confidential(ly)?|in confidence|off the record|keep (it|this) (private|quiet|to yourself)|not for (the|any) (wider|client|others?)|only for you|only you know|(don'?t|do not|please don'?t) (tell|share|repeat|forward)|kisi ko mat)\b`), "it asks for discretion"},
	{regexp.MustCompile(`(?i)\b(salar(y|ies)|payslip|earns?|is paid|pay (is|rise|cut)|a year with|compensation|bonus)\b`), "it is about somebody's pay"},
	{regexp.MustCompile(`(?i)\b(surgery|hospital|doctor|diagnos\w+|pregnan\w+|medical|illness|therapy|tabiyat)\b`), "it is about somebody's health"},
	{regexp.MustCompile(`(?i)\b(final warning|disciplinary|performance (review|plan)|resign(ed|s|ing|ation)?|laid off|fired)\b`), "it is about somebody's employment"},
}

// Guarded says why a text is kept from the shared section, "" when it is not.
func Guarded(text string) string {
	for _, g := range guarded {
		if g.re.MatchString(text) {
			return g.why
		}
	}
	return ""
}
