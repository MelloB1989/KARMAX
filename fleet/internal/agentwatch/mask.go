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
	{"://", regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^\s/:@"'<>]*:)([^\s@"'<>]+)(@)`)},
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
	// flag is a password given to a program, and login one with a name before it.
	flag    = regexp.MustCompile(`(?i)(--?[a-z-]*(?:password|passwd|passphrase|secret|token|api-?key|access-?key)[a-z-]*(?:\s+|=))("[^"]*"|'[^']*'|[^\s"']+)`)
	login   = regexp.MustCompile(`(\s(?:-u|--user|--proxy-user)[\s=]*["']?[^\s:"']+:)([^\s"']+)`)
	sshpass = regexp.MustCompile(`(\b(?:sshpass\s+-p|(?:mysql|mysqldump|mariadb|mariadb-dump)\b[^\n|;&]*?\s-p)\s?)("[^"]*"|'[^']*'|[^\s"']+)`)
	// value is what a name is given, right behind it.
	value = regexp.MustCompile("^([\"']?\\s*(?::=|=>|[:=])\\s*)(\"(?:[^\"\\\\\\n]|\\\\.)*\"|'(?:[^'\\\\\\n]|\\\\.)*'|`[^`\\n]*`|[^\\s\"'`,;(){}\\[\\]<>]+)")
	// envLine is a line of an .env file.
	envLine = regexp.MustCompile(`(?m)(^|[\s"'])((?:export\s+)?[A-Za-z_][A-Za-z0-9_]*=)("[^"]*"|'[^']*'|[^\s"']+)`)

	secretName = regexp.MustCompile(`(?i)` + secretWord)
	literal    = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	secretFile = regexp.MustCompile(`(?i)(^|[/\s"'=])(\.env(\.[a-z0-9_.-]+)?|[a-z0-9_-]+\.env|\.netrc|\.pgpass|\.npmrc|\.pypirc|\.htpasswd|id_(rsa|dsa|ecdsa|ed25519)|[^/\s"']+\.(pem|key|p12|pfx|jks|keystore|kdbx|age)|[^/\s"']*(credentials?|secrets?)(\.(json|ya?ml|toml|ini|txt|env))?)($|[\s"';|&)<>])`)
)

// secretWords are what secretWord finds, in small letters.
var secretWords = []string{"password", "passwd", "passphrase", "pwd", "secret", "token", "api_key", "api-key", "apikey", "private_key", "private-key", "privatekey",
	"access_key", "access-key", "accesskey", "encryption_key", "encryption-key", "encryptionkey", "signing_key", "signing-key", "signingkey", "credential",
	"connection_string", "connection-string", "connectionstring", "conn_str", "conn-str", "connstr", "dsn"}

const secretWord = `passw(?:or)?d|passwd|passphrase|pwd|secret|token|api[_-]?key|apikey|private[_-]?key|access[_-]?key|encryption[_-]?key|signing[_-]?key|credential|connection[_-]?string|conn[_-]?str|dsn`

// Blank is a text without what looks like a secret in it.
func Blank(s string) string {
	for _, x := range shapes {
		switch {
		case !strings.Contains(s, x.hint):
		case x.hint == "://":
			s = x.re.ReplaceAllString(s, "${1}"+blank+"${3}")
		default:
			s = x.re.ReplaceAllString(s, blank)
		}
	}
	env := secretFile.MatchString(s)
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
	return runs(s)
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
	if has("-") {
		s = replace(flag, s, second)
	}
	if has(" -u", "\t-u", "-user") {
		s = replace(login, s, second)
	}
	if has("sshpass", "mysql", "mariadb") {
		s = replace(sshpass, s, second)
	}
	s = given(s)
	if env {
		s = replace(envLine, s, func(g []string, _ string) string { return g[1] + g[2] + hide(g[3]) })
	}
	return s
}

// given blanks what a name that says secret is given.
func given(s string) string {
	inName := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.'
	}
	var b strings.Builder
	last := 0
	low := lower(s)
	for i := 0; i < len(s); i++ {
		n := 0
		if strings.IndexByte("pstacedk", low[i]) >= 0 { // what the names begin with
			for _, w := range secretWords {
				if strings.HasPrefix(low[i:], w) {
					n = len(w)
					break
				}
			}
		}
		if n == 0 || i < last {
			continue
		}
		from, to := i, i+n
		for from > last && inName(s[from-1]) {
			from--
		}
		for to < len(s) && inName(s[to]) {
			to++
		}
		i = to - 1
		v := value.FindStringSubmatchIndex(s[to:])
		if v == nil || codes(s[from:to], s[to+v[2]:to+v[3]], s[to+v[4]:to+v[5]], s[to+v[5]:]) {
			continue
		}
		b.WriteString(s[last : to+v[4]])
		b.WriteString(hide(s[to+v[4] : to+v[5]]))
		last = to + v[5]
	}
	return b.String() + s[last:]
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

// codes says a value is a program's text, not a secret: a type, a call, a variable.
func codes(name, sep, value, after string) bool {
	if value[0] == '"' || value[0] == '\'' || value[0] == '`' {
		return len(value) <= 2
	}
	if strings.HasPrefix(after, "(") || strings.HasPrefix(after, "[") || strings.HasPrefix(after, "{") {
		return true
	}
	if strings.TrimSpace(sep) == "=" && strings.TrimSpace(sep) == sep && strings.ToUpper(name) == name { // NAME=value
		return false
	}
	return len(value) < 6 || !strings.ContainsAny(value, "0123456789!#%&*+/^~?") && !strings.ContainsRune(value, '-')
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
// through mask, what goes by a secret's name or into a file of secrets not at
// all, and of a subagent only what it is for.
func Input(tool, in string, mask func(string) string) string {
	var f struct {
		Path     string `json:"file_path"`
		Notebook string `json:"notebook_path"`
		What     string `json:"description"`
		Kind     string `json:"subagent_type"`
	}
	_ = json.Unmarshal([]byte(in), &f)
	if tool == "Task" || tool == "Agent" {
		b, _ := json.Marshal(map[string]string{"description": mask(f.What), "subagent_type": mask(f.Kind)})
		return string(b)
	}
	closed := secretFile.MatchString(f.Path + " ")
	var b strings.Builder
	last, name, value := 0, "", false // value: the literal that comes is the value of name
	for _, at := range literal.FindAllStringIndex(in, -1) {
		var s string
		if json.Unmarshal([]byte(in[at[0]:at[1]]), &s) != nil {
			s = in[at[0]+1 : at[1]-1]
		}
		after := strings.TrimLeft(in[at[1]:], " \t\r\n")
		isValue := value && strings.TrimSpace(in[last:at[0]]) == ":"
		was := s
		s = begun(s)
		if strings.HasPrefix(after, ":") {
			name, value = s, true
			s = mask(s)
		} else {
			switch {
			case isValue && s != "" && (secretName.MatchString(name) || closed && name != "file_path"):
				s = blank
			default:
				s = mask(s)
			}
			value = false
		}
		b.WriteString(in[last:at[0]])
		if s == was {
			b.WriteString(in[at[0]:at[1]])
		} else {
			j, _ := json.Marshal(s)
			b.Write(j)
		}
		last = at[1]
	}
	b.WriteString(mask(in[last:]))
	return b.String()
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
