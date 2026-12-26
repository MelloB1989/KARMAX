package memory

import (
	"regexp"
	"slices"
	"strings"
)

// A number that names one thing: a pull request, an issue, a ticket, an
// invoice, an order. The same number in another repository or project is
// another thing, so a number keeps its scope when the text gives one. Dates,
// amounts, times and phone numbers name no such thing and are never read as
// one.

// numRef is one such number as a text gives it.
type numRef struct {
	kind  string // a family of kinds ("pr", "issue", ...); "" for a bare #12
	scope string // the repository or project, lower case; "" when not given
	num   string // the number, without leading zeros
}

// numKinds are the words that say what a number names, by family.
var numKinds = map[string]string{
	"pr": "pr", "prs": "pr", "pull": "pr", "mr": "pr", "merge": "pr",
	"issue": "issue", "issues": "issue", "bug": "issue",
	"ticket": "ticket", "tickets": "ticket", "case": "ticket", "incident": "ticket", "task": "ticket", "story": "ticket",
	"invoice": "invoice", "invoices": "invoice", "inv": "invoice", "bill": "invoice", "receipt": "invoice",
	"order": "order", "po": "order", "quote": "order", "quotation": "order",
}

var (
	// owner/repo#12 and repo#12.
	scopedHash = regexp.MustCompile(`(?i)(?:^|[\s(\[,;:])([a-z0-9][a-z0-9_.-]*(?:/[a-z0-9_.-]+)?)#(\d{1,7})\b`)
	// A bare #12, not an HTML entity and not part of a word.
	bareHash = regexp.MustCompile(`(?:^|[\s(\[,;:])#(\d{1,7})\b`)
	// A project's key: ABC-123.
	keyRef = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9})-(\d{1,7})\b`)
	// A kind and its number: PR 12, pull request #12, invoice no. 2041,
	// order: 5521, INV-0042 after its kind.
	kindRef = regexp.MustCompile(`(?i)\b(pull requests?|merge requests?|[a-z]{2,9})\s*(?:no\.?|number|num|nr\.?)?\s*[:#]?\s*#?([a-z]{0,4}[-/]?\d[\d-]{0,12})\b`)
	// What is a date, a time, an amount or a phone number.
	notNumber = regexp.MustCompile(`^(\d{4}-\d{1,2}(-\d{1,2})?|\d{1,2}-\d{1,2}-\d{2,4}|\d{10,})$`)
)

// numRefs are the numbers a text names, each once.
func numRefs(text string) []numRef {
	var out []numRef
	seen := map[numRef]bool{}
	add := func(r numRef) {
		r.num = strings.TrimLeft(r.num, "0")
		if r.num == "" || seen[r] {
			return
		}
		seen[r] = true
		out = append(out, r)
	}
	for _, m := range scopedHash.FindAllStringSubmatch(text, -1) {
		add(numRef{scope: strings.ToLower(m[1]), num: m[2]})
	}
	for _, m := range bareHash.FindAllStringSubmatch(text, -1) {
		add(numRef{num: m[1]})
	}
	for _, m := range keyRef.FindAllStringSubmatch(text, -1) {
		if _, isKind := numKinds[strings.ToLower(m[1])]; isKind {
			continue // INV-0042 is the kind's own, below
		}
		add(numRef{kind: "key", scope: strings.ToLower(m[1]), num: m[2]})
	}
	for _, i := range kindRef.FindAllStringSubmatchIndex(text, -1) {
		word := strings.ToLower(strings.Fields(text[i[2]:i[3]])[0])
		kind, ok := numKinds[word]
		if !ok {
			continue
		}
		raw := text[i[4]:i[5]]
		if notNumber.MatchString(raw) || amountAfter(text[i[5]:]) || amountAfter(text[i[3]:i[4]]) {
			continue
		}
		num := raw
		if j := strings.LastIndexAny(num, "-/"); j >= 0 {
			num = num[j+1:]
		}
		if strings.Trim(num, "0123456789") != "" || len(num) > 9 {
			continue
		}
		add(numRef{kind: kind, scope: scopeNear(text, i[0], i[1]), num: num})
	}
	// A number read twice, once with less said of it ("#412" in "acme/web PR
	// #412"), is the one with more.
	var kept []numRef
	for _, r := range out {
		if !slices.ContainsFunc(out, func(o numRef) bool { return o != r && o.num == r.num && moreSaid(o, r) }) {
			kept = append(kept, r)
		}
	}
	return kept
}

// moreSaid reports whether a says all b says of a number and more.
func moreSaid(a, b numRef) bool {
	return (b.scope == "" || b.scope == a.scope) && (b.kind == "" || b.kind == a.kind) && (a.scope != b.scope || a.kind != b.kind)
}

// amountAfter reports text that makes the number before it an amount, a time
// or a fraction: a decimal point, a colon, a currency or a percent.
func amountAfter(text string) bool {
	t := strings.TrimSpace(text)
	for _, p := range []string{".", ":", "%", "$", "€", "£", "₹", "rs", "inr", "usd", "eur", "am", "pm", "h ", "hrs", "min"} {
		if strings.HasPrefix(strings.ToLower(t), p) && (p != "." || len(t) > 1 && t[1] >= '0' && t[1] <= '9') {
			return true
		}
	}
	return false
}

// scopeNear is the repository or project written next to a kind and its
// number: "karmax PR 12", "PR 12 in karmax", "PR 12 (owner/repo)". A word with
// a slash is one; any other is one only when a scoped number elsewhere uses it
// (see scopes), which the caller checks.
func scopeNear(text string, from, to int) string {
	before := strings.Fields(text[:from])
	after := strings.Fields(text[to:])
	clean := func(w string) string { return strings.ToLower(strings.Trim(w, "()[]{}<>,.;:!?…'\"`*“”‘’")) }
	if len(after) >= 2 && slices.Contains([]string{"in", "of", "on", "for", "at", "from"}, strings.ToLower(after[0])) {
		return clean(after[1])
	}
	if len(after) >= 1 && strings.HasPrefix(after[0], "(") {
		return clean(after[0])
	}
	if len(before) >= 1 {
		if w := clean(before[len(before)-1]); w != "" && !stopword(w) {
			return w
		}
	}
	return ""
}

// sameThing reports whether a note's number names the thing a question's
// does: the same number, a kind that may be the same, and no other scope. A
// note that gives no scope names the question's only when the note mentions
// that scope somewhere.
func sameThing(q, n numRef, note string) bool {
	if q.num != n.num {
		return false
	}
	if q.kind != "" && n.kind != "" && q.kind != n.kind {
		return false
	}
	if (q.kind == "key") != (n.kind == "key") && q.kind != "" && n.kind != "" {
		return false
	}
	switch {
	case q.scope == "" || q.scope == n.scope:
		return true
	case n.scope != "" && strings.Contains(q.scope, "/") && strings.Contains(n.scope, "/"):
		return false // two owners' repositories
	case n.scope != "":
		return lastPart(q.scope) == lastPart(n.scope)
	default:
		return strings.Contains(strings.ToLower(note), lastPart(q.scope))
	}
}

// lastPart is a scope without its owner: owner/repo is repo.
func lastPart(scope string) string {
	if i := strings.LastIndex(scope, "/"); i >= 0 {
		return scope[i+1:]
	}
	return scope
}
