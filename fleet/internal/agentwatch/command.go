package agentwatch

import (
	"regexp"
	"slices"
	"strings"
)

// What is given to a program as a password has often no name that says so:
// docker login -p x, redis-cli -a x, echo x | docker login --password-stdin.
// Here the text is read as a shell would read it, roughly and in one pass.

// takes is how a program is given its password.
type takes struct {
	next  string // the flags with the password behind them, or glued to them
	glued string // the flags that only have it glued to them
	pair  string // the flags with name:password
}

var programs = map[string]takes{}

func init() {
	for names, t := range map[string]takes{
		"redis-cli valkey-cli keydb-cli": {next: "-a"},
		"mysql mysqldump mysqladmin mysqlimport mysqlcheck mysqlshow mysqlsh mysqlslap mysqlbinlog mysql_upgrade mycli " +
			"mariadb mariadb-dump mariadb-admin mariadb-import mariadb-check mariadb-show mariadb-binlog 7z 7za 7zr 7zz rar unrar": {glued: "-p"},
		"sshpass mongo mongosh mongodump mongorestore mongoexport mongoimport mongostat cqlsh rabbitmqadmin useradd usermod rdesktop": {next: "-p"},
		"sqlcmd osql isql bcp tsql zip unzip zipcloak ipmitool mosquitto_pub mosquitto_sub":                                           {next: "-P"},
		"ldapsearch ldapadd ldapmodify ldapdelete ldapwhoami ldapcompare ldapmodrdn":                                                  {next: "-w"},
		"ldappasswd":                      {next: "-w -a -s"},
		"plink pscp psftp putty nodetool": {next: "-pw"},
		"snmpget snmpwalk snmpset snmpbulkwalk snmpbulkget": {next: "-A -X -c"},
		"openssl":                      {next: "-k -K"},
		"xfreerdp xfreerdp3 wlfreerdp": {glued: "/p:"},
		"curl":                         {pair: "-u -U -E --user --proxy-user --cert --proxy-cert"},
		"http https xh xhs":            {pair: "-a --auth"},
		"ab":                           {pair: "-A -P"},
		"smbclient rpcclient smbget smbmap winexe lftp":        {pair: "-U -u --user"},
		"sqlplus sqlldr expdp impdp rman":                      {},
		"htpasswd rabbitmqctl wpa_passphrase vault cf sudo gh": {},
		"echo printf print write-output write-host chpasswd":   {},
		"docker podman nerdctl ssh scp sftp mosh passwd kinit": {},
		"pass vncpasswd smbpasswd cryptsetup kubectl oc aws":   {},
		"vercel wrangler fly flyctl doppler supabase netlify":  {},
	} {
		for _, name := range strings.Fields(names) {
			programs[name] = t
		}
	}
}

// What the next word of a command is.
const (
	aWord = iota
	aPassword
	aPair // name:password
	aSet  // name=password
)

// command is what is known of a command by the words of it so far.
type command struct {
	program string
	t       takes
	next    int
	login   bool // docker login, az login, …
	secrets bool // gh secret set, kubectl create secret, …
	kept    bool // what is set there is a secret, whatever its name
	first   bool // a word was there
	says    bool // it writes its words: echo
	all     bool // every word from here on is a password
	place   int  // the password is the place-th word from here on that is no flag
	stdin   bool // it reads a password
}

var (
	digits    = regexp.MustCompile(`^[0-9]{1,5}$`)
	longFlags = []string{"-profile", "-port", "-path", "-project", "-provider", "-prod", "-prefix", "-print", "-parallel", "-page"}
)

// word takes the command's next word and returns where in it a password begins, -1 for none.
func (c *command) word(w string) int {
	next, first := c.next, !c.first
	c.next, c.first = aWord, true
	switch next {
	case aPassword:
		return 0
	case aPair:
		return behind(w, ":%,")
	case aSet:
		return behind(w, "=")
	}
	if w == "" {
		return -1
	}
	if w[0] == '-' || strings.HasPrefix(w, "/p:") {
		return c.flag(w)
	}
	if c.all {
		return 0
	}
	if c.place > 0 {
		if c.place--; c.place == 0 {
			return 0
		}
		return -1
	}
	if len(w) > 64 {
		return c.other(w)
	}
	low := lower(w)
	name := strings.TrimSuffix(low[strings.LastIndexAny(low, `/\`)+1:], ".exe")
	if t, ok := programs[name]; ok && !c.says {
		switch {
		case name == "pass" && !first, name == "print" && !first: // words of every day
			return -1
		}
		*c = command{program: name, t: t, first: true, login: c.login, secrets: c.secrets}
		switch name {
		case "echo", "printf", "print", "write-output", "write-host":
			c.says = true
		case "chpasswd", "vncpasswd", "smbpasswd", "kinit", "cryptsetup":
			c.stdin = true
		case "wpa_passphrase":
			c.place = 2
		}
		return -1
	}
	switch low {
	case "login", "signin":
		c.login = !slices.Contains([]string{"ssh", "scp", "sftp", "mosh"}, c.program)
		if c.program == "vault" {
			c.place = 1
		}
	case "auth":
		switch c.program {
		case "redis-cli", "valkey-cli", "keydb-cli":
			c.all = true
		case "cf":
			c.place = 2
		}
	case "password":
		if strings.HasSuffix(c.program, "admin") {
			c.place = 1
		}
	case "add_user", "change_password", "authenticate_user":
		if c.program == "rabbitmqctl" {
			c.place = 2
		}
	case "secret", "secrets", "kv":
		c.secrets = c.program != "" && !c.says
	case "set", "put", "create", "add", "write", "patch", "import":
		if c.secrets || c.program == "vault" || c.program == "vercel" {
			c.kept, c.stdin = true, true
		}
	case "insert":
		c.stdin = c.stdin || c.program == "pass"
	default:
		return c.other(w)
	}
	return -1
}

// other is a word that is no flag and no name of what to do.
func (c *command) other(w string) int {
	switch c.program {
	case "openssl":
		if strings.HasPrefix(w, "pass:") {
			return len("pass:")
		}
	case "sqlplus", "sqlldr", "expdp", "impdp", "rman":
		if at := strings.IndexByte(w, '/'); at > 0 && !strings.ContainsAny(w[:at], ".:~") {
			return at + 1
		}
	}
	if c.kept {
		return behind(w, "=")
	}
	return -1
}

func (c *command) flag(w string) int {
	name, _, set := strings.Cut(w, "=")
	switch {
	case strings.HasPrefix(name, "--") && strings.HasSuffix(name, "-stdin") && len(name) > len("--stdin"), name == "--with-token", name == "--passphrase-fd",
		name == "--stdin" && c.program == "passwd",
		c.program == "sudo" && !strings.HasPrefix(name, "--") && strings.Contains(name, "S"),
		c.program == "htpasswd" && !strings.HasPrefix(name, "--") && strings.Contains(name, "i"):
		c.stdin = true
	case name == "--from-literal":
		if set {
			if at := behind(w[len(name)+1:], "="); at >= 0 {
				return len(name) + 1 + at
			}
			return -1
		}
		c.next = aSet
		return -1
	case c.kept && (name == "-b" || name == "--body"), c.program == "aws" && (name == "--secret-string" || name == "--value"):
		if set {
			return len(name) + 1
		}
		c.next = aPassword
		return -1
	}
	if c.program == "htpasswd" && c.place > 0 && (name == "-C" || name == "-r") { // a number is behind it
		c.place++
		return -1
	}
	if c.program == "htpasswd" && !strings.HasPrefix(name, "--") && strings.Contains(name, "b") {
		if c.place = 3; strings.Contains(name, "n") {
			c.place = 2
		}
		return -1
	}
	if c.login && (name == "-p" || strings.HasPrefix(w, "-p") && !slices.ContainsFunc(longFlags, func(f string) bool { return strings.HasPrefix(w, f) })) {
		return c.given(w, "-p")
	}
	for f := range strings.FieldsSeq(c.t.next) {
		if strings.HasPrefix(w, f) {
			return c.given(w, f)
		}
	}
	if f := c.t.glued; f != "" && strings.HasPrefix(w, f) && len(w) > len(f) {
		return len(f)
	}
	for f := range strings.FieldsSeq(c.t.pair) {
		at := len(f)
		switch {
		case strings.HasPrefix(f, "--"):
			if name != f {
				continue
			}
		case strings.HasPrefix(w, "--"):
			continue
		case !strings.HasPrefix(w, f): // curl -su name:password
			n := strings.IndexByte(w, f[1])
			if c.program != "curl" || n < 0 || strings.Trim(w[1:n], "sSkLfvigIOJNGqa#0123456789") != "" {
				continue
			}
			at = n + 1
		}
		if at == len(w) {
			c.next = aPair
			return -1
		}
		if n := behind(w[at:], ":%,"); n >= 0 {
			return at + n
		}
		return -1
	}
	return -1
}

// given is the password glued to the flag f, or the next word is it.
func (c *command) given(w, f string) int {
	if w == f || w == f+"=" {
		c.next = aPassword
		return -1
	}
	if w[len(f)] == '=' {
		return len(f) + 1
	}
	return len(f)
}

func behind(w, signs string) int {
	if at := strings.IndexAny(w, signs); at >= 0 && at+1 < len(w) {
		return at + 1
	}
	return -1
}

// span is a part of a text.
type span struct{ from, to int }

// reader goes through a text and notes the passwords in its commands.
type reader struct {
	s     string
	found []span
	inner []span // the quotes with several words in the word that was last read
}

// commands blanks the passwords that programs are given.
func commands(s string) string {
	r := &reader{s: s}
	r.read(0, len(s), 0)
	return blankSpans(s, r.found)
}

// blankSpans blanks the parts of s, those that lie in another one once.
func blankSpans(s string, parts []span) string {
	if len(parts) == 0 {
		return s
	}
	slices.SortFunc(parts, func(a, b span) int {
		if a.from != b.from {
			return a.from - b.from
		}
		return b.to - a.to
	})
	var b strings.Builder
	last := 0
	for _, p := range parts {
		if p.from < last || p.from >= p.to {
			continue
		}
		b.WriteString(s[last:p.from])
		b.WriteString(hide(s[p.from:p.to]))
		last = p.to
	}
	return b.String() + s[last:]
}

// taken is a value that another place gives: a variable, a template, a command's answer.
var taken = regexp.MustCompile(`^(?:\$\{?(?:env:)?[A-Za-z_][A-Za-z0-9_]*(?:[:}].*)?|\$[({].*|%[A-Za-z_]+%|\{\{.*|\$)$`)

func (r *reader) note(from, to int) {
	if v := r.s[from:to]; v != "" && !(len(v) < 400 && taken.MatchString(v)) {
		r.found = append(r.found, span{from, to})
	}
}

// deepest is how many quotes in quotes are read: bash -c "ssh pc2 'redis-cli -a x'".
const deepest = 4

func (r *reader) read(i, to, deep int) {
	s := r.s
	var (
		c     command
		said  []span // what the commands of this pipeline say to the next
		stdin bool   // one of them reads a password
		here  string // the end of a here document
		text  bool   // the next word is a here string
		last  byte   // the last sign that is no space
	)
	end := func() {
		if stdin || c.stdin {
			for _, x := range said {
				r.note(x.from, x.to)
			}
		}
		said, c = said[:0], command{}
	}
	for i < to {
		ch := s[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r':
			i++
			continue
		case ch == '\n':
			i++
			if here != "" {
				from := i
				i = r.document(i, to, here, stdin || c.stdin)
				here = ""
				if i > from {
					last = '\n'
				}
			}
			if last != '|' && last != '\\' && last != '`' {
				end()
				stdin = false
			}
			last = '\n'
			continue
		case ch == '|' && i+1 < to && s[i+1] != '|' && (i == 0 || s[i-1] != '|'):
			stdin = stdin || c.stdin
			c = command{}
		case ch == ';' || ch == ')' || ch == '|' || ch == '&' && (i == 0 || s[i-1] != '>'):
			if here == "" {
				end()
				stdin = false
			}
			c = command{}
		case ch == '<':
			c.next = aWord
			if strings.HasPrefix(s[i:to], "<<<") {
				i, last, text = i+3, ch, true
				continue
			}
			if strings.HasPrefix(s[i:to], "<<") {
				if g := hereEnd.FindStringSubmatchIndex(s[i:min(to, i+100)]); g != nil {
					here = s[i+g[2] : i+g[3]]
					i, last = i+g[1], ch
					continue
				}
			}
		case strings.IndexByte("&>([]{},", ch) >= 0:
		default:
			from := i
			var in span
			var quoted bool
			i, in, quoted = r.wordAt(i, to)
			last = s[i-1]
			if i == from+1 && ch == '\\' { // a line that goes on
				continue
			}
			w := s[in.from:in.to]
			literal := quoted && !c.first
			if len(r.inner) > 0 && c.next == aWord && !c.all && deep < deepest {
				for _, x := range slices.Clone(r.inner) {
					r.read(x.from, x.to, deep+1)
				}
			}
			if says := c.says; text || says || literal {
				text = false
				if says && (strings.HasPrefix(w, "-") && len(w) < 4 || format.MatchString(w)) {
					continue
				}
				said = append(said, in)
				if says {
					continue
				}
			}
			small := c.program == "" && digits.MatchString(w)
			if at := c.word(w); at >= 0 && !small {
				r.note(in.from+at, in.to)
			}
			continue
		}
		last = ch
		i++
	}
	end()
}

var (
	hereEnd = regexp.MustCompile(`^<<[-~]?[ \t]*["'\\]*([A-Za-z_][A-Za-z0-9_]*)["']*`)
	// format is what printf is told of the words behind it.
	format = regexp.MustCompile(`^(?:%[-0-9.]*[a-z]|\\[a-z0-9]|[ :])+$`)
)

// document goes behind a here document, and notes its lines if a password is read from it.
func (r *reader) document(i, to int, name string, secret bool) int {
	if !secret { // it may be a script: it is read as any other text
		return i
	}
	for i < to {
		line := r.s[i:to]
		if n := strings.IndexByte(line, '\n'); n >= 0 {
			line = line[:n]
		}
		v := strings.TrimSpace(line)
		if v == name {
			return i + len(line)
		}
		at := i + strings.Index(line, v)
		r.note(at, at+len(v))
		i = min(to, i+len(line)+1)
	}
	return i
}

// wordAt is the word at i: where it ends, what of it is within its quotes, and whether it has some.
func (r *reader) wordAt(i, to int) (end int, in span, quoted bool) {
	s, from := r.s, i
	r.inner = r.inner[:0]
	within := func(open, shut int) {
		if strings.IndexByte(s[open:shut], ' ') >= 0 {
			r.inner = append(r.inner, span{open, shut})
		}
	}
	if open, shut := r.quote(i, to); shut > 0 {
		within(open, shut)
		in, quoted = span{open, shut}, true
		i = shut + open - i
		if i >= to || strings.IndexByte(blanks+"|;&<>(),]}:\\\"'`", s[i]) >= 0 {
			return i, in, true
		}
	} else if open > i { // a quote that does not end
		i, from = open, open
		if i >= to || strings.IndexByte(blanks, s[i]) >= 0 {
			return i, span{i, i}, false
		}
	}
	for i < to && strings.IndexByte(blanks+"|;&<>()", s[i]) < 0 {
		if s[i] == '\\' && i+1 < to && (s[i+1] == ' ' || s[i+1] == '\\') {
			i += 2
			continue
		}
		if s[i] == '\\' && i+1 < to && (s[i+1] == '\n' || s[i+1] == '\r') {
			break
		}
		open, shut := r.quote(i, to)
		if open == i {
			i++
			continue
		}
		after := open
		if after >= to || shut < 0 || strings.IndexByte(blanks+",;)]}|&", s[after]) >= 0 { // the end of a quote around the command
			if i == from {
				i = open
			}
			break
		}
		within(open, shut)
		i = shut + open - i
	}
	if i == from {
		return i + 1, span{i, i}, false
	}
	i = min(i, to)
	if quoted {
		return i, span{from, i}, true
	}
	return i, span{from, from + len(strings.TrimRight(s[from:i], ","))}, false
}

// quote is where what the quote at i holds begins and ends: \"x\" too. Without a quote there
// it begins at i, and without an end shut is -1.
func (r *reader) quote(i, to int) (open, shut int) {
	s, n := r.s, i
	for n < to && n < i+8 && s[n] == '\\' {
		n++
	}
	if n >= to || s[n] != '"' && s[n] != '\'' && s[n] != '`' {
		return i, -1
	}
	n++
	mark := s[i:n]
	for at, most := n, min(to, n+4096); ; {
		x := strings.Index(s[at:most], mark)
		if x < 0 {
			return n, -1
		}
		if at += x; mark == "'" || at == n || s[at-1] != '\\' {
			return n, at
		}
		at += len(mark)
	}
}
