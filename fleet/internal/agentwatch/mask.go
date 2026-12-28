package agentwatch

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

// What looks like a secret, for those that fleetd does not hold: many may watch
// an agent, and it reads and writes what it needs. A word too much blanked is
// the better mistake.

const blank = "[secret]"

// shapes are blanked wherever they are; each is looked for only in a text that has its hint.
var shapes = []struct {
	hint string
	re   *regexp.Regexp
}{
	{"PRIVATE KEY", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----(?:[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|[\s\S]*)`)},
	{"gh", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`)},
	{"github_pat_", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`)},
	{"glpat-", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}`)},
	{"k", regexp.MustCompile(`\b[spr]k[-_](?:ant|proj|live|test|svcacct|or)[-_][A-Za-z0-9_-]{10,}`)},
	{"sk-", regexp.MustCompile(`\bsk-[A-Za-z0-9]{20,}`)},
	{"xox", regexp.MustCompile(`\bxox[a-z]-[A-Za-z0-9-]{10,}`)},
	{"xapp-", regexp.MustCompile(`\bxapp-[A-Za-z0-9-]{10,}`)},
	{"hooks.slack.com", regexp.MustCompile(`https://hooks\.slack\.com/services/[A-Za-z0-9/_-]+`)},
	{"IA", regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`)},
	{"AIza", regexp.MustCompile(`\bAIza[A-Za-z0-9_-]{30,}`)},
	{"ya29.", regexp.MustCompile(`\bya29\.[A-Za-z0-9._-]{20,}`)},
	{"GOCSPX-", regexp.MustCompile(`\bGOCSPX-[A-Za-z0-9_-]{20,}`)},
	{"eyJ", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}(?:\.[A-Za-z0-9_-]*)?`)},
	{"SG.", regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`)},
	{"tskey-", regexp.MustCompile(`\btskey-[A-Za-z0-9-]{10,}`)},
	{"AGE-SECRET-KEY-", regexp.MustCompile(`\bAGE-SECRET-KEY-[A-Z0-9]{20,}`)},
	{":", regexp.MustCompile(`\b[0-9]{8,10}:[A-Za-z0-9_-]{35}\b`)},
	{"://", regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^\s/:@"'<>]*)(:[^\s@"'<>]+)?@`)},
	{"npm", regexp.MustCompile(`\bnpm[-_][A-Za-z0-9_-]{20,}`)},
	{"hf", regexp.MustCompile(`\bhf[-_][A-Za-z0-9_-]{20,}`)},
	{"dop_v1", regexp.MustCompile(`\bdop_v1[-_][A-Za-z0-9_-]{20,}`)},
	{"shpat", regexp.MustCompile(`\bshpat[-_][A-Za-z0-9_-]{20,}`)},
	{"whsec", regexp.MustCompile(`\bwhsec[-_][A-Za-z0-9_-]{20,}`)},
	{"lin_api", regexp.MustCompile(`\blin_api[-_][A-Za-z0-9_-]{20,}`)},
	{"ntn", regexp.MustCompile(`\bntn[-_][A-Za-z0-9_-]{20,}`)},
	{"secret", regexp.MustCompile(`\bsecret[-_][A-Za-z0-9_-]{20,}`)},
	{"dckr_pat", regexp.MustCompile(`\bdckr_pat[-_][A-Za-z0-9_-]{20,}`)},
	{"pypi", regexp.MustCompile(`\bpypi[-_][A-Za-z0-9_-]{20,}`)},
}

// hints are in a line, in small letters, that one of the expressions below can be about.
var hints = []string{"passw", "passphrase", "pwd", "secret", "token", "key", "credential", "conn", "dsn", "bearer", "basic", "authorization", "cookie", " -u", "--user", "--proxy-user", "sshpass", "mysql", "mariadb"}

var (
	// scheme is a header's credential.
	scheme = regexp.MustCompile(`(?i)(\b(?:bearer|basic|token)\s+)([A-Za-z0-9._~+/=-]{12,})`)
	header = regexp.MustCompile(`(?i)(\b(?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:[a-z]+\s+)?|\b(?:set-)?cookie["']?\s*:\s*["']?|\bx-[a-z-]*(?:key|token|secret)["']?\s*:\s*["']?)([^\s"'\\][^"'\n\r\\]*)`)
	// login is a password given to a program behind a name.
	login   = regexp.MustCompile(`(\s(?:-u|--user|--proxy-user)[\s=]*["']?[^\s:"']+:)([^\s"']+)`)
	sshpass = regexp.MustCompile(`(\b(?:sshpass\s+-p|(?:mysql|mysqldump|mariadb|mariadb-dump)\b[^\n|;&]*?\s-p)\s?)("[^"]*"|'[^']*'|[^\s"']+)`)
	// envLine is a line of an .env file.
	envLine = regexp.MustCompile(`(?m)(^|[\s"'])((?:export\s+)?[A-Za-z_][A-Za-z0-9_]*=)("[^"]*"|'[^']*'|[^\s"']+)`)

	// into is what is written into a file: a here document's lines, or what is echoed.
	into       = regexp.MustCompile(`(<<-?\s*["'\\]*[A-Za-z_][A-Za-z0-9_]*["'\\]*[^\n]*\n)([\s\S]*)`)
	echo       = regexp.MustCompile(`(\b(?:echo|printf)\s+(?:-[a-zA-Z]+\s+)*)("[^"]*"|'[^']*'|[^\s"'|>&;]+)`)
	literal    = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	secretFile = regexp.MustCompile(`(?i)(?:^|[/\s"'=@:>])(?:` + secretBase + `)(?:$|[\s"';|&)<>\\,])`)
	wholeFile  = regexp.MustCompile(`(?i)(?:^|[/\\])(?:` + secretBase + `)$`)
)

// secretBase is a file of secrets, by its name.
const secretBase = `\.env[a-z0-9_.-]*|[a-z0-9_.-]+\.env|\.netrc|_netrc|\.pgpass|\.npmrc|\.pypirc|\.htpasswd|\.git-credentials|\.vault-token|id_(?:rsa|dsa|ecdsa|ed25519)[a-z0-9_.-]*|` +
	`[^/\s"'\\]+\.(?:pem|key|p12|pfx|jks|keystore|kdbx|age|ppk)|[a-z0-9_.-]*kubeconfig[a-z0-9_.-]*|\.kube[/\\]config|\.docker[/\\]config\.json|` +
	`credentials?[a-z0-9_.-]*|[^/\s"'\\]*(?:credentials?|secrets?)(?:\.(?:json|ya?ml|toml|ini|txt|env))?`

// fileHints are in every name that secretBase is about, in small letters.
var fileHints = []string{".env", "netrc", ".pgpass", ".npmrc", ".pypirc", ".htpasswd", ".vault-token", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", ".pem", ".key", ".p12", ".pfx",
	".jks", ".keystore", ".kdbx", ".age", ".ppk", "kubeconfig", "credential", "secret"}

// namesFile says that a file of secrets is named in s. Only the words with a hint are looked at.
func namesFile(s string) bool {
	low := lower(s)
	for _, h := range []string{".kube/config", ".kube\\config", ".docker/config", ".docker\\config"} {
		if strings.Contains(low, h) {
			return true
		}
	}
	const ends = blanks + "\"'`;|&)<>,/\\=@:"
	for _, h := range fileHints {
		for at, done := 0, 0; ; {
			n := strings.Index(low[at:], h)
			if n < 0 {
				break
			}
			from, to := at+n, at+n+len(h)
			at = to
			if from < done {
				continue
			}
			for least := max(0, from-200); from > least && strings.IndexByte(ends, s[from-1]) < 0; {
				from--
			}
			for most := min(len(s), to+200); to < most && strings.IndexByte(ends, s[to]) < 0; {
				to++
			}
			if done = to; (to == len(s) || s[to] != '/') && secretFile.MatchString(s[from:to]) {
				return true
			}
		}
	}
	return false
}

// userinfo blanks the password in a URL, and a token that stands for the user.
func userinfo(g []string, _ string) string {
	user, pass := g[2], g[3]
	if pass != "" {
		pass = ":" + hide(pass[1:])
	}
	if web := strings.HasPrefix(lower(g[1]), "http"); user != "" && (web && pass == "" || random(user)) {
		user = hide(user)
	}
	return g[1] + user + pass + "@"
}

// Blank is a text without what looks like a secret in it.
func Blank(s string) string {
	for _, x := range shapes {
		switch {
		case !strings.Contains(s, x.hint):
		case x.hint == "://":
			s = replace(x.re, s, userinfo)
		default:
			s = x.re.ReplaceAllString(s, blank)
		}
	}
	env := namesFile(s)
	s = tables(commands(s))
	var b strings.Builder
	last := 0 // what is before it is in b
	for at := 0; at < len(s); {
		end, hinted := at, false
		for more := true; more && end < len(s); { // the lines with a hint, and one after them: a value may be there
			line := s[end:]
			if n := strings.IndexByte(line, '\n'); n >= 0 {
				line = line[:n+1]
			}
			more = env || hint(line)
			hinted = hinted || more
			end += len(line)
		}
		if hinted {
			b.WriteString(s[last:at])
			b.WriteString(named(s[at:end], env))
			last = end
		}
		at = end
	}
	if last > 0 {
		b.WriteString(s[last:])
		s = b.String()
	}
	if strings.Contains(s, "value") || strings.Contains(s, "Value") {
		s = replace(ahead, s, func(g []string, _ string) string {
			if sounds(g[4]) == isSecret {
				g[2] = hide(g[2])
			}
			return g[1] + g[2] + g[3] + g[4]
		})
	}
	if env { // the lines that go into a file: which one is not looked at
		if strings.Contains(s, "<<") {
			s = replace(into, s, func(g []string, _ string) string { return g[1] + hereLines(g[1], g[2]) })
		}
		s = replace(echo, s, func(g []string, _ string) string { return g[1] + hide(g[2]) })
	}
	return runs(given(s, 0))
}

// hereLines blanks a here document: head is the line that begins it.
func hereLines(head, body string) string {
	end := strings.TrimLeft(head[2:], "- \t\"'\\")
	n := 0
	for n < len(end) && inName(end[n]) {
		n++
	}
	end = end[:n]
	for at := 0; at < len(body); {
		to := lineEnd(body, at)
		if strings.Trim(body[at:to], " \t\"'") == end {
			if at == 0 {
				return body
			}
			return blank + "\n" + body[at:]
		}
		at = to + 1
	}
	return blank
}

// lower is s in small letters, byte for byte.
func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func hint(line string) bool {
	low := lower(line)
	return slices.ContainsFunc(hints, func(h string) bool { return strings.Contains(low, h) })
}

// named blanks what a name before it says is a secret.
func named(s string, env bool) string {
	low := lower(s)
	has := func(hs ...string) bool {
		return slices.ContainsFunc(hs, func(h string) bool { return strings.Contains(low, h) })
	}
	second := func(g []string, _ string) string { return g[1] + hide(g[2]) }
	if has("authorization", "cookie", "x-") {
		s = replace(header, s, second)
	}
	if has("bearer", "basic", "token") {
		s = scheme.ReplaceAllString(s, "${1}"+blank)
	}
	if has(" -u", "\t-u", "-user") {
		s = replace(login, s, second)
	}
	if has("sshpass", "mysql", "mariadb") {
		s = replace(sshpass, s, second)
	}
	if env {
		s = replace(envLine, s, func(g []string, _ string) string { return g[1] + g[2] + hide(g[3]) })
	}
	return s
}

// runs blanks each run of 40 and more letters of both kinds and digits: no word is that.
func runs(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		at := i
		var small, big, digit bool
		for ; i < len(s); i++ {
			c := s[i]
			switch {
			case c >= 'a' && c <= 'z':
				small = true
			case c >= 'A' && c <= 'Z':
				big = true
			case c >= '0' && c <= '9':
				digit = true
			case c != '+' && c != '-' && c != '_':
				goto end
			}
		}
	end:
		if i-at >= 40 && small && big && digit {
			b.WriteString(s[last:at])
			b.WriteString(blank)
			last = i
		}
		i++
	}
	return b.String() + s[last:]
}

// hide is a value blanked, its quotes kept. A variable's name is none.
func hide(v string) string {
	q := ""
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'' || v[0] == '`') && v[len(v)-1] == v[0] {
		q, v = v[:1], v[1:len(v)-1]
	}
	if v == "" || variable.MatchString(v) || strings.HasPrefix(v, blank) || strings.HasPrefix(v, "[secret:") {
		return q + v + q
	}
	return q + blank + q
}

var variable = regexp.MustCompile(`^(?:\$\{?[A-Za-z_][A-Za-z0-9_]*\}?|\$\([^)]*\)|<[^>]*>|%s|\*+)$`)

// replace is ReplaceAllStringFunc with the groups and what comes after a match.
func replace(re *regexp.Regexp, s string, with func(g []string, after string) string) string {
	var b strings.Builder
	last := 0
	for _, at := range re.FindAllStringSubmatchIndex(s, -1) {
		g := make([]string, len(at)/2)
		for i := range g {
			if at[2*i] >= 0 {
				g[i] = s[at[2*i]:at[2*i+1]]
			}
		}
		b.WriteString(s[last:at[0]])
		b.WriteString(with(g, s[at[1]:]))
		last = at[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// inputMost is how much of one text in a tool's input is looked at: less than that is shown of it.
const inputMost = 32 << 10

// begun is a long text's beginning, up to a space: a secret is not cut in two.
func begun(s string) string {
	if len(s) <= inputMost {
		return s
	}
	s = s[:inputMost]
	return s[:strings.LastIndexAny(s, " \t\r\n")+1] + "…"
}

// Input is a tool's input, JSON, as a watcher sees it: each string in it
// through mask, what goes by a secret's name not at all, whatever it is in;
// with the name of a file of secrets nothing but that name; and of a subagent
// only what it is for.
func Input(tool, in string, mask func(string) string) string {
	if tool == "Task" || tool == "Agent" {
		var f struct {
			What string `json:"description"`
			Kind string `json:"subagent_type"`
		}
		_ = json.Unmarshal([]byte(in), &f)
		b, _ := json.Marshal(map[string]string{"description": mask(f.What), "subagent_type": mask(f.Kind)})
		return string(b)
	}
	if !json.Valid([]byte(in)) {
		return mask(in)
	}
	w := &walk{in: in, mask: mask, pairs: pairs(in)}
	for _, at := range literal.FindAllStringIndex(in, -1) {
		if s := unquoted(in[at[0]:at[1]]); isFile(s) && !strings.HasPrefix(strings.TrimLeft(in[at[1]:], blanks), ":") {
			w.closed = true
		}
	}
	w.value(noSecret)
	return w.out.String()
}

// isFile says that s is the path of a file of secrets, and nothing else.
func isFile(s string) bool {
	return len(s) < 4096 && !strings.ContainsAny(s, "\n\"'") && wholeFile.MatchString(strings.TrimSpace(s))
}

func unquoted(lit string) (s string) {
	if json.Unmarshal([]byte(lit), &s) != nil {
		return lit
	}
	return s
}

// walk goes through valid JSON and writes it as it may be seen, as it is laid out.
type walk struct {
	in     string
	at     int
	out    strings.Builder
	mask   func(string) string
	pairs  map[int]bool
	closed bool // it is about a file of secrets
}

func (w *walk) space() {
	from := w.at
	w.at = skip(w.in, w.at, len(w.in), blanks)
	w.out.WriteString(w.in[from:w.at])
}

func (w *walk) sign() {
	w.out.WriteByte(w.in[w.at])
	w.at++
}

// peek is where the string at at ends.
func (w *walk) peek() int {
	end := w.at + 1
	for w.in[end] != '"' {
		if w.in[end] == '\\' {
			end++
		}
		end++
	}
	return end + 1
}

// literal is the string at at, and moves behind it.
func (w *walk) literal() (lit, s string) {
	end := w.peek()
	lit = w.in[w.at:end]
	w.at = end
	return lit, unquoted(lit)
}

func (w *walk) put(lit, was, s string) {
	if s == was {
		w.out.WriteString(lit)
		return
	}
	j, _ := json.Marshal(s)
	w.out.Write(j)
}

// text writes a string that is a value, how secret the names above it say it is.
func (w *walk) text(how int) (s string) {
	lit, s := w.literal()
	switch {
	case s == "":
		w.put(lit, s, s)
	case how == isSecret || how == maybeSecret && random(s) || w.closed && !isFile(s):
		w.put(lit, s, blank)
	default:
		w.put(lit, s, w.mask(begun(s)))
	}
	return s
}

func (w *walk) value(how int) {
	w.space()
	switch w.in[w.at] {
	case '"':
		w.text(how)
	case '{':
		w.object(how)
	case '[':
		w.array(how)
	default:
		from := w.at
		for w.at < len(w.in) && strings.IndexByte(blanks+",]}", w.in[w.at]) < 0 {
			w.at++
		}
		v := w.in[from:w.at]
		if number := strings.IndexByte("-0123456789", v[0]) >= 0; number && (w.closed || how == isSecret && len(v) > 3) {
			v = `"` + blank + `"`
		}
		w.out.WriteString(v)
	}
	w.space()
}

// beside are the names in a pair of a name and its value that say no value.
var beside = []string{"name", "key", "id", "variable", "header", "field", "type", "kind", "description"}

// pairs finds the objects that are the name of a secret and its value, by
// where they begin: {"name": "API_TOKEN", "value": …}.
func pairs(in string) map[int]bool {
	type open struct {
		at  int // -1 for an array
		key string
	}
	var stack []open
	out := map[int]bool{}
	for w := (&walk{in: in}); w.at < len(in); {
		switch in[w.at] {
		case '{':
			stack = append(stack, open{at: w.at})
		case '[':
			stack = append(stack, open{at: -1})
		case '}', ']':
			stack = stack[:len(stack)-1]
		case '"':
			_, s := w.literal()
			if len(stack) == 0 || stack[len(stack)-1].at < 0 {
				continue
			}
			top := &stack[len(stack)-1]
			if next := skip(in, w.at, len(in), blanks); next < len(in) && in[next] == ':' {
				top.key = lower(s)
			} else if slices.Contains(beside[:6], top.key) && len(s) < 200 && !strings.ContainsAny(s, blanks) && sounds(s) == isSecret {
				out[top.at] = true
			}
			continue
		}
		w.at++
	}
	return out
}

func (w *walk) object(how int) {
	pair := w.pairs[w.at]
	w.sign()
	for {
		w.space()
		switch w.in[w.at] {
		case '}':
			w.sign()
			return
		case ',':
			w.sign()
			continue
		}
		lit, name := w.literal()
		w.put(lit, name, w.mask(begun(name)))
		w.space()
		w.sign() // the colon
		of := max(how, sounds(name))
		if pair && !slices.Contains(beside, lower(name)) {
			of = isSecret
		}
		w.value(of)
	}
}

// array blanks what follows a secret's name in it too: ["--token", "x"].
func (w *walk) array(how int) {
	w.sign()
	was := ""
	var c command
	for {
		w.space()
		switch w.in[w.at] {
		case ']':
			w.sign()
			return
		case ',':
			w.sign()
			continue
		case '"':
		default:
			w.value(how)
			was = ""
			continue
		}
		of := how
		switch {
		case was == "" || strings.ContainsAny(was, blanks+"=:"):
		case sounds(was) == isSecret, was == "-p" && c.t.glued == "-p", was == "-u", was == "--user", was == "--proxy-user":
			of = isSecret
		}
		if word := unquoted(w.in[w.at:w.peek()]); !strings.ContainsAny(word, blanks) || c.next != aWord {
			if at := c.word(word); at >= 0 && !(c.program == "" && digits.MatchString(word)) {
				of = isSecret
			}
		}
		was = w.text(of)
	}
}

// Target is all that detail: words shows of a tool's input: what it is on.
func Target(tool, in string, mask func(string) string) string {
	var f map[string]any
	_ = json.Unmarshal([]byte(in), &f)
	out := map[string]string{}
	for _, k := range []string{"file_path", "notebook_path", "path", "description", "skill", "subagent_type"} {
		if s, _ := f[k].(string); s != "" {
			out[k] = clip(mask(s))
			break
		}
	}
	if s, _ := f["url"].(string); s != "" && len(out) == 0 {
		s, _, _ = strings.Cut(s, "?")
		out["url"] = clip(mask(s))
	}
	if s, _ := f["command"].(string); s != "" && len(out) == 0 { // its program alone
		if w := strings.Fields(s); len(w) > 0 && program.MatchString(w[0]) {
			out["command"] = mask(path.Base(w[0]))
		}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

var program = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,80}$`)

func clip(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:199]) + "…"
	}
	return s
}
