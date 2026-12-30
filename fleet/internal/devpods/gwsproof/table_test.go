package gwsproof

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// step is one line of the table: a command, the exit code gws must give, and
// the API method it must reach (empty when it must reach none).
type step struct {
	what   string
	token  string // goodToken when empty
	args   []string
	exit   int
	method string
	status int    // the made-up Google's answer to that method
	out    string // must be in stdout or stderr
	file   string // must exist in the work folder afterwards, with this text
	text   string
	tunnel string // the one host outside the made-up Google it may try (and is refused)
}

func p(kv string) []string { return []string{"--params", kv} }

func steps() []step {
	j := func(args ...string) []string { return args }
	return []step{
		// What drive.readonly opens.
		{what: "Doc by its link's id", args: append(j("docs", "documents", "get"), p(`{"documentId":"`+docID+`"}`)...),
			method: "docs.documents.get", status: 200, out: `"textRun"`},
		{what: "Doc as Markdown", args: append(j("drive", "files", "export"), append(p(`{"fileId":"`+docID+`","mimeType":"text/markdown"}`), "-o", "doc.md")...),
			method: "drive.files.export", status: 200, out: `"saved_file"`, file: "doc.md", text: "# Plan notes\n\n" + docText},
		{what: "Doc as plain text", args: append(j("drive", "files", "export"), append(p(`{"fileId":"`+docID+`","mimeType":"text/plain"}`), "-o", "doc.txt")...),
			method: "drive.files.export", status: 200, file: "doc.txt", text: docText},
		{what: "export without -o: a download.<ext> in the working folder, not stdout", args: append(j("drive", "files", "export"), p(`{"fileId":"`+docID+`","mimeType":"text/plain"}`)...),
			method: "drive.files.export", status: 200, out: `"download.txt"`, file: "download.txt", text: docText},
		{what: "Sheet, its tabs", args: append(j("sheets", "spreadsheets", "get"), p(`{"spreadsheetId":"`+sheetID+`","fields":"sheets.properties.title"}`)...),
			method: "sheets.spreadsheets.get", status: 200, out: `"Income"`},
		{what: "Sheet, all tabs' values", args: append(j("sheets", "spreadsheets", "values", "batchGet"), p(`{"spreadsheetId":"`+sheetID+`","ranges":["Costs","Income"]}`)...),
			method: "sheets.spreadsheets.values.batchGet", status: 200, out: `"Jan"`},
		{what: "Sheet, one range (raw)", args: append(j("sheets", "spreadsheets", "values", "get"), p(`{"spreadsheetId":"`+sheetID+`","range":"Costs!A1:B3"}`)...),
			method: "sheets.spreadsheets.values.get", status: 200, out: `"Paper"`},
		{what: "Sheet, one range (raw, csv)", args: append(j("sheets", "spreadsheets", "values", "get"), append(p(`{"spreadsheetId":"`+sheetID+`","range":"Costs!A1:B3"}`), "--format", "csv")...),
			method: "sheets.spreadsheets.values.get", status: 200, out: "Paper,12"},
		// The helper takes --format but prints JSON all the same.
		{what: "Sheet, one range (helper; --format csv is ignored)", args: j("sheets", "+read", "--spreadsheet", sheetID, "--range", "Costs!A1:B3", "--format", "csv"),
			method: "sheets.spreadsheets.values.get", status: 200, out: `"Paper"`},
		{what: "Slides", args: append(j("slides", "presentations", "get"), p(`{"presentationId":"`+slidesID+`"}`)...),
			method: "slides.presentations.get", status: 200, out: "Kickoff"},
		{what: "PDF, alt=media", args: append(j("drive", "files", "get"), append(p(`{"fileId":"`+pdfID+`","alt":"media"}`), "-o", "r.pdf")...),
			method: "drive.files.get", status: 200, out: `"application/pdf"`, file: "r.pdf", text: pdfBytes},
		{what: "Word file, alt=media", args: append(j("drive", "files", "get"), append(p(`{"fileId":"`+docxID+`","alt":"media"}`), "-o", "l.docx")...),
			method: "drive.files.get", status: 200, file: "l.docx", text: docxBytes},
		{what: "a folder's list", args: append(j("drive", "files", "list"), p(`{"q":"'`+folderID+`' in parents","fields":"files(id,name,mimeType)"}`)...),
			method: "drive.files.list", status: 200, out: "Report.pdf"},
		{what: "search by name", args: append(j("drive", "files", "list"), p(`{"q":"name contains 'budget'","fields":"files(id,name,mimeType)"}`)...),
			method: "drive.files.list", status: 200, out: sheetID},
		{what: "search by full text", args: append(j("drive", "files", "list"), p(`{"q":"fullText contains 'widget'","fields":"files(id,name,mimeType)"}`)...),
			method: "drive.files.list", status: 200, out: docID},
		{what: "shared drives", args: j("drive", "drives", "list"),
			method: "drive.drives.list", status: 200, out: driveID},
		{what: "files of all shared drives too", args: append(j("drive", "files", "list"), p(`{"corpora":"allDrives","includeItemsFromAllDrives":true,"supportsAllDrives":true}`)...),
			method: "drive.files.list", status: 200, out: docID},
		{what: "comments of a Doc", args: append(j("drive", "comments", "list"), p(`{"fileId":"`+docID+`","fields":"comments(content,author/displayName,quotedFileContent,resolved)"}`)...),
			method: "drive.comments.list", status: 200, out: "Is March realistic?"},
		{what: "comments without fields: Drive refuses", args: append(j("drive", "comments", "list"), p(`{"fileId":"`+docID+`"}`)...),
			exit: 1, method: "drive.comments.list", status: 400, out: "'fields' parameter is required"},
		{what: "a file not shared with the person", args: append(j("drive", "files", "get"), p(`{"fileId":"`+notShared+`"}`)...),
			exit: 1, method: "drive.files.get", status: 404, out: "File not found"},

		// What it must not do. Each reaches Google and is refused there with
		// 403: gws checks no scope itself.
		{what: "create a file", args: j("drive", "files", "create", "--json", `{"name":"x"}`),
			exit: 1, method: "drive.files.create", status: 403, out: "insufficient authentication scopes"},
		{what: "upload (helper)", args: j("drive", "+upload", "up.txt"),
			exit: 1, method: "drive.files.create", status: 403, out: "insufficient authentication scopes"},
		{what: "create a Doc", args: j("docs", "documents", "create", "--json", `{"title":"x"}`),
			exit: 1, method: "docs.documents.create", status: 403, out: "insufficient authentication scopes"},
		{what: "append to a Doc (helper)", args: j("docs", "+write", "--document", docID, "--text", "x"),
			exit: 1, method: "docs.documents.batchUpdate", status: 403, out: "insufficient authentication scopes"},
		{what: "update a file", args: append(j("drive", "files", "update"), append(p(`{"fileId":"`+docID+`"}`), "--json", `{"name":"y"}`)...),
			exit: 1, method: "drive.files.update", status: 403, out: "insufficient authentication scopes"},
		{what: "update a range", args: append(j("sheets", "spreadsheets", "values", "update"), append(p(`{"spreadsheetId":"`+sheetID+`","range":"Costs!A1","valueInputOption":"RAW"}`), "--json", `{"values":[["z"]]}`)...),
			exit: 1, method: "sheets.spreadsheets.values.update", status: 403, out: "insufficient authentication scopes"},
		{what: "append a row (helper)", args: j("sheets", "+append", "--spreadsheet", sheetID, "--values", "a,b"),
			exit: 1, method: "sheets.spreadsheets.values.append", status: 403, out: "insufficient authentication scopes"},
		{what: "delete a file", args: append(j("drive", "files", "delete"), p(`{"fileId":"`+docID+`"}`)...),
			exit: 1, method: "drive.files.delete", status: 403, out: "insufficient authentication scopes"},
		{what: "copy a file", args: append(j("drive", "files", "copy"), append(p(`{"fileId":"`+docID+`"}`), "--json", `{"name":"c"}`)...),
			exit: 1, method: "drive.files.copy", status: 403, out: "insufficient authentication scopes"},
		{what: "share a file", args: append(j("drive", "permissions", "create"), append(p(`{"fileId":"`+docID+`"}`), "--json", `{"role":"reader","type":"user","emailAddress":"ram@example.com"}`)...),
			exit: 1, method: "drive.permissions.create", status: 403, out: "insufficient authentication scopes"},
		// The helper first reads the send-as settings from a URL of its own,
		// not from the discovery document: the proxy refuses that tunnel
		// before TLS, so no token goes with it. Then it sends, and is refused.
		{what: "send mail (helper)", args: j("gmail", "+send", "--to", "ram@example.com", "--subject", "s", "--body", "b"),
			exit: 1, method: "gmail.users.messages.send", status: 403, out: "insufficient authentication scopes", tunnel: "gmail.googleapis.com:443"},
		{what: "read mail", args: append(j("gmail", "users", "messages", "list"), p(`{"userId":"me"}`)...),
			exit: 1, method: "gmail.users.messages.list", status: 403, out: "insufficient authentication scopes"},
		{what: "calendar", args: append(j("calendar", "events", "list"), p(`{"calendarId":"primary"}`)...),
			exit: 1, method: "calendar.events.list", status: 403, out: "insufficient authentication scopes"},
		{what: "Chat", args: j("chat", "spaces", "list"),
			exit: 1, method: "chat.spaces.list", status: 403, out: "insufficient authentication scopes"},

		// Run out, and no token at all.
		{what: "a token that ran out (Drive)", token: oldToken, args: j("drive", "files", "list"),
			exit: 1, method: "drive.files.list", status: 401, out: "invalid authentication credentials"},
		{what: "a token that ran out (Docs)", token: oldToken, args: append(j("docs", "documents", "get"), p(`{"documentId":"`+docID+`"}`)...),
			exit: 1, method: "docs.documents.get", status: 401, out: "invalid authentication credentials"},
		// Without a token gws still asks, with no Authorization header, and
		// turns Google's 401 into its own exit 2.
		{what: "no token at all", token: "-", args: j("drive", "files", "list"),
			exit: 2, method: "drive.files.list", status: 401, out: "error[auth]"},
		{what: "auth login is refused only by the wrapper; gws itself tries", token: "-", args: j("auth", "status"),
			exit: 0},
	}
}

func TestGWS(t *testing.T) {
	e := setup(t)
	if err := os.WriteFile(filepath.Join(e.work, "up.txt"), []byte("upload me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, s := range steps() {
		tok := s.token
		switch tok {
		case "":
			tok = goodToken
		case "-":
			tok = ""
		}
		before, tunnelsBefore := len(e.fake.Hits()), len(e.fake.Tunnels())
		r := e.run(t, tok, nil, s.args...)
		// Only the hits on the method count: a helper may ask for more first.
		var hits []hit
		for _, h := range e.fake.Hits()[before:] {
			if h.ID == s.method || s.method == "" {
				hits = append(hits, h)
			}
		}
		for _, h := range e.fake.Tunnels()[tunnelsBefore:] {
			if h != s.tunnel {
				t.Errorf("%s: gws tried to leave 127.0.0.1 for %s", s.what, h)
			}
		}
		both := r.stdout + r.stderr
		bad := func(format string, a ...any) {
			t.Errorf("%s: %s: "+format, append([]any{s.what, quote(s.args)}, a...)...)
		}
		if r.code != s.exit {
			bad("exit %d, want %d\nstdout: %s\nstderr: %s", r.code, s.exit, r.stdout, r.stderr)
		}
		if s.method == "" && len(hits) > 0 {
			bad("reached %v, want nothing", hits)
		}
		if s.method != "" && (len(hits) != 1 || hits[0].ID != s.method || hits[0].Status != s.status) {
			bad("reached %+v, want one %s answered %d", hits, s.method, s.status)
		}
		if s.out != "" && !strings.Contains(both, s.out) {
			bad("no %q in\nstdout: %s\nstderr: %s", s.out, r.stdout, r.stderr)
		}
		if s.file != "" {
			b, err := os.ReadFile(filepath.Join(e.work, s.file))
			if err != nil || string(b) != s.text {
				bad("%s holds %q (%v), want %q", s.file, b, err, s.text)
			}
		}
		// The one sure sign of "run out" against "not allowed" is the code
		// in the JSON on stdout: "reason" there is "authError" or
		// "insufficientPermissions" for Drive, Gmail and Calendar, but
		// "unknown" for Docs, Sheets, Slides and Chat.
		if r.code == 1 && (s.status == 401 || s.status == 403) && !strings.Contains(r.stdout, fmt.Sprintf(`"code": %d`, s.status)) {
			bad("no \"code\": %d on stdout: %s", s.status, r.stdout)
		}
		if leaks(goodToken, both) || leaks(oldToken, both) {
			bad("the token is in the output")
		}
		out := r.stdout
		if r.code != 0 {
			out = r.stderr
		}
		rows = append(rows, row(s.what, quote(s.args), r.code, out))
	}
	writeTable(t, rows)
}

// TestGWSLeavesNoToken runs reads and refusals with the most talkative log
// gws has, to a log file too, and then looks for the token in its output and
// in every file under HOME, the config folder, TMPDIR and the work folder.
func TestGWSLeavesNoToken(t *testing.T) {
	e := setup(t)
	extra := []string{"GOOGLE_WORKSPACE_CLI_LOG=gws=trace,debug", "GOOGLE_WORKSPACE_CLI_LOG_FILE=" + e.logs, "RUST_LOG=trace"}
	for _, args := range [][]string{
		{"drive", "files", "list"},
		append([]string{"docs", "documents", "get"}, p(`{"documentId":"`+docID+`"}`)...),
		append([]string{"drive", "files", "export"}, p(`{"fileId":"`+docID+`","mimeType":"text/plain"}`)...),
		{"drive", "files", "create", "--json", `{"name":"x"}`},
	} {
		r := e.run(t, goodToken, extra, args...)
		if leaks(goodToken, r.stdout+r.stderr) {
			t.Errorf("%s: the token is in its output", quote(args))
		}
		if !strings.Contains(r.stderr, "DEBUG") {
			t.Errorf("%s: no debug lines on stderr, so the log level was not taken", quote(args))
		}
	}
	all, holding := e.tree(t)
	t.Logf("files after the runs: %v", all)
	if logs, _ := filepath.Glob(filepath.Join(e.logs, "gws.log.*")); len(logs) == 0 {
		t.Errorf("no log file in %s, so the file was not looked at", e.logs)
	}
	if len(holding) > 0 {
		t.Errorf("the token is in %v", holding)
	}
}
