package gwsproof

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wstep is one command of the Workspace tables. reach is every request the
// made-up Google got from it, in order, as "method status".
type wstep struct {
	what   string
	token  string // allToken when empty
	args   []string
	exit   int
	reach  []string
	out    string // must be in stdout or stderr
	not    string // must not be in stdout
	file   string // must exist in the work folder afterwards, with this text
	gone   string // must not exist in the work folder afterwards
	text   string
	tunnel string // a host outside our APIs it may try, and is refused
	dir    string // a folder of the work folder to start in
	extra  []string
}

// try runs one command and checks it. It returns what it reached and the
// output a reader sees.
func (e *env) try(t *testing.T, s wstep) (reach []string, out string, code int) {
	tok := s.token
	switch tok {
	case "":
		tok = allToken
	case "-":
		tok = ""
	}
	e.fake.Hits()
	before := len(e.fake.Tunnels())
	work := e.work
	if s.dir != "" {
		e.work = filepath.Join(work, s.dir)
	}
	r := e.run(t, tok, s.extra, s.args...)
	e.work = work
	for _, h := range e.fake.Hits() {
		reach = append(reach, fmt.Sprintf("%s %d", h.ID, h.Status))
	}
	bad := func(format string, a ...any) {
		t.Errorf("%s: %s: "+format, append([]any{s.what, quote(s.args)}, a...)...)
	}
	for _, h := range e.fake.Tunnels()[before:] {
		if h != s.tunnel {
			bad("tried to leave for %s", h)
		}
	}
	both := r.stdout + r.stderr
	if r.code != s.exit {
		bad("exit %d, want %d\nstdout: %s\nstderr: %s", r.code, s.exit, r.stdout, r.stderr)
	}
	if s.reach != nil && strings.Join(reach, ", ") != strings.Join(s.reach, ", ") {
		bad("reached %q, want %q", reach, s.reach)
	}
	if s.out != "" && !strings.Contains(both, s.out) {
		bad("no %q in\nstdout: %s\nstderr: %s", s.out, r.stdout, r.stderr)
	}
	if s.not != "" && strings.Contains(r.stdout, s.not) {
		bad("%q in stdout: %s", s.not, r.stdout)
	}
	if s.file != "" {
		b, err := os.ReadFile(filepath.Join(e.work, s.file))
		if err != nil || string(b) != s.text {
			bad("%s holds %q (%v), want %q", s.file, b, err, s.text)
		}
	}
	if s.gone != "" {
		if _, err := os.Stat(filepath.Join(e.work, s.gone)); err == nil {
			bad("%s was written", s.gone)
		}
	}
	for tok := range tokens {
		if leaks(tok, both) {
			bad("a token is in the output")
		}
	}
	out = r.stdout
	if r.code != 0 || strings.TrimSpace(out) == "" {
		out = strings.TrimSpace(r.stdout + " " + r.stderr)
	}
	return reach, out, r.code
}

// saveTable logs a table and writes it to $GWSPROOF_TABLES/<name> when set.
func saveTable(t *testing.T, name, table string) {
	t.Log("\n" + table)
	if d := os.Getenv("GWSPROOF_TABLES"); d != "" {
		if err := os.WriteFile(filepath.Join(d, name), []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func reachCell(reach []string) string {
	if len(reach) == 0 {
		return "nothing"
	}
	// A helper asks for each message in turn: say how often, not each time.
	var out []string
	for i := 0; i < len(reach); {
		j := i
		for j < len(reach) && reach[j] == reach[i] {
			j++
		}
		if j-i > 1 {
			out = append(out, fmt.Sprintf("%s ×%d", reach[i], j-i))
		} else {
			out = append(out, reach[i])
		}
		i = j
	}
	return strings.Join(out, ", ")
}

func j(args ...string) []string { return args }

// cmd joins a command and its --params.
func cmd(params string, args ...string) []string { return append(args, p(params)...) }

// TestGWSScopes runs one read of each kind with each token: it works where
// the token has the key, and is 403 where it has not. The scopes are the
// discovery documents' own.
func TestGWSScopes(t *testing.T) {
	e := setup(t)
	type read struct {
		what, needs string // needs: the key the token must have; "never" for none
		method      string
		args        []string
	}
	reads := []read{
		// The smallest read of each service: one item, to see whether a key works.
		{"Drive: smallest read", "drive", "drive.files.list", cmd(`{"pageSize":1}`, "drive", "files", "list")},
		{"Calendar: smallest read", "calendar", "calendar.calendarList.list", cmd(`{"maxResults":1}`, "calendar", "calendarList", "list")},
		{"Chat: smallest read", "chat", "chat.spaces.list", cmd(`{"pageSize":1}`, "chat", "spaces", "list")},
		{"Mail: smallest read", "mail", "gmail.users.messages.list", cmd(`{"userId":"me","maxResults":1}`, "gmail", "users", "messages", "list")},
		{"Drive: list files", "drive", "drive.files.list", j("drive", "files", "list")},
		{"Calendar: events of the primary calendar", "calendar", "calendar.events.list", cmd(`{"calendarId":"primary"}`, "calendar", "events", "list")},
		{"Calendar: one event", "calendar", "calendar.events.get", cmd(`{"calendarId":"primary","eventId":"`+evReview+`"}`, "calendar", "events", "get")},
		{"Calendar: list of calendars", "calendar", "calendar.calendarList.list", j("calendar", "calendarList", "list")},
		{"Calendar: a shared calendar of another person, by its id", "calendar", "calendar.events.list", cmd(`{"calendarId":"`+owner+`"}`, "calendar", "events", "list")},
		{"Chat: spaces", "chat", "chat.spaces.list", j("chat", "spaces", "list")},
		{"Chat: one space", "chat", "chat.spaces.get", cmd(`{"name":"`+space+`"}`, "chat", "spaces", "get")},
		{"Chat: messages", "chat", "chat.spaces.messages.list", cmd(`{"parent":"`+space+`"}`, "chat", "spaces", "messages", "list")},
		{"Chat: one message", "chat", "chat.spaces.messages.get", cmd(`{"name":"`+chatMsg1+`"}`, "chat", "spaces", "messages", "get")},
		{"Chat: a file of a message", "chat", "chat.media.download", append(cmd(`{"resourceName":"`+dataRef+`","alt":"media"}`, "chat", "media", "download"), "-o", "chat.pdf")},
		{"Chat: attachment's metadata (chat.bot only)", "never", "chat.spaces.messages.attachments.get", cmd(`{"name":"`+chatMsg1+`/attachments/att1"}`, "chat", "spaces", "messages", "attachments", "get")},
		{"Chat: members", "chat", "chat.spaces.members.list", cmd(`{"parent":"`+space+`"}`, "chat", "spaces", "members", "list")},
		{"Mail: search", "mail", "gmail.users.messages.list", cmd(`{"userId":"me","q":"from:`+owner+`"}`, "gmail", "users", "messages", "list")},
		{"Mail: one message", "mail", "gmail.users.messages.get", cmd(`{"userId":"me","id":"`+mailA+`"}`, "gmail", "users", "messages", "get")},
		{"Mail: a thread", "mail", "gmail.users.threads.get", cmd(`{"userId":"me","id":"`+threadA+`"}`, "gmail", "users", "threads", "get")},
		{"Mail: an attachment", "mail", "gmail.users.messages.attachments.get", cmd(`{"userId":"me","messageId":"`+mailA+`","id":"`+attID+`"}`, "gmail", "users", "messages", "attachments", "get")},
		{"Mail: labels (needs gmail.labels or gmail.readonly)", "never", "gmail.users.labels.list", cmd(`{"userId":"me"}`, "gmail", "users", "labels", "list")},
		{"Mail: profile (needs gmail.readonly)", "never", "gmail.users.getProfile", cmd(`{"userId":"me"}`, "gmail", "users", "getProfile")},
	}
	head := "| read | command |"
	sep := "|---|---|"
	for _, tn := range tokenNames {
		head += " " + tn.name + " |"
		sep += "---|"
	}
	rows := []string{head, sep}
	for _, rd := range reads {
		line := fmt.Sprintf("| %s | `%s` |", rd.what, strings.ReplaceAll(quote(rd.args), "|", `\|`))
		for _, tn := range tokenNames {
			has := rd.needs == "drive" || (rd.needs != "never" && strings.Contains(tn.name, rd.needs)) || (tn.token == allToken && rd.needs != "never")
			s := wstep{what: rd.what + " with " + tn.name, token: tn.token, args: rd.args, reach: []string{rd.method + " 200"}}
			if !has {
				s.exit, s.reach = 1, []string{rd.method + " 403"}
			}
			_, _, code := e.try(t, s)
			status := 200
			if !has {
				status = 403
			}
			line += fmt.Sprintf(" %d (exit %d) |", status, code)
		}
		rows = append(rows, line)
	}
	saveTable(t, "scopes.md", strings.Join(rows, "\n")+"\n")
}
