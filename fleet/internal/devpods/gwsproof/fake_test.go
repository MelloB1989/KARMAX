package gwsproof

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

// The made-up tokens. goodToken opens what the contract allows (drive.readonly,
// openid, email, profile); oldToken stands for one that has run out. Google
// answers both an old and a wrong token with the same 401, so the server does
// too: gws cannot tell them apart, and neither can a brief.
const (
	goodToken = "ya29.made-up-token-for-gwsproof-0123456789abcdef"
	oldToken  = "ya29.made-up-token-that-ran-out-0123456789abcdef"
)

// granted is what goodToken opens, in the long names the discovery documents
// use for a method's scopes.
var granted = map[string]bool{
	"https://www.googleapis.com/auth/drive.readonly": true,
	"openid":  true,
	"email":   true,
	"profile": true,
	"https://www.googleapis.com/auth/userinfo.email":   true,
	"https://www.googleapis.com/auth/userinfo.profile": true,
}

// Made-up files. The IDs have the shape of real ones, as a link gives them
// (docs.google.com/document/d/<id>/edit).
const (
	docID      = "1DocAbCdEfGhIjKlMnOpQrStUvWxYz0123456789ab"
	sheetID    = "1SheetBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789a"
	slidesID   = "1SlidesCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	pdfID      = "1PdfDeFgHiJkLmNoPqRsTuVwXyZ0123456789abcd"
	docxID     = "1DocxEfGhIjKlMnOpQrStUvWxYz0123456789abcd"
	folderID   = "1FolderFgHiJkLmNoPqRsTuVwXyZ0123456789abc"
	notShared  = "1NotSharedGhIjKlMnOpQrStUvWxYz0123456789"
	driveID    = "0ATeamDriveMadeUpUk9PVA"
	docText    = "Quarterly plan: ship the widget by March.\n"
	pdfBytes   = "%PDF-1.4\n% made-up pdf for gwsproof\n%%EOF\n"
	docxBytes  = "PK\x03\x04 made-up docx for gwsproof"
	mimeDoc    = "application/vnd.google-apps.document"
	mimeSheet  = "application/vnd.google-apps.spreadsheet"
	mimeSlides = "application/vnd.google-apps.presentation"
	mimeFolder = "application/vnd.google-apps.folder"
	mimeDocx   = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
)

type file struct {
	ID, Name, Mime, Parent, Text string
}

var files = []file{
	{docID, "Plan notes", mimeDoc, folderID, docText},
	{sheetID, "Budget", mimeSheet, folderID, ""},
	{slidesID, "Kickoff deck", mimeSlides, folderID, "Kickoff"},
	{pdfID, "Report.pdf", "application/pdf", folderID, ""},
	{docxID, "Letter.docx", mimeDocx, "", ""},
	{folderID, "Project", mimeFolder, "", ""},
}

var tabs = map[string][][]string{
	"Costs":  {{"Item", "Cost"}, {"Paper", "12"}, {"Ink", "30"}},
	"Income": {{"Month", "Amount"}, {"Jan", "100"}},
}

func findFile(id string) (file, bool) {
	for _, f := range files {
		if f.ID == id {
			return f, true
		}
	}
	return file{}, false
}

// method is one method of a discovery document, with what the server needs to
// route a request to it and to check the token's scopes.
type method struct {
	ID, HTTP string
	re       *regexp.Regexp
	literal  int // length of the fixed part, so the most specific path wins
	Scopes   []string
}

type hit struct {
	Host, Method, Path, Query, ID string
	Status                        int
}

// fake is the made-up Google: one listener per API, as each has its own
// rootUrl, and one more that gws reaches as its HTTPS proxy.
type fake struct {
	t       *testing.T
	apis    map[string]*httptest.Server // "drive_v3" → its server
	methods map[string][]method
	proxy   *httptest.Server

	real   map[string]string // "drive_v3" → "www.googleapis.com/drive/v3/", where Google has it
	inner  *http.Server      // serves the tunnels it intercepts
	conns  *connListener
	caFile string // the made-up authority, for SSL_CERT_FILE

	mu      sync.Mutex
	hits    []hit
	tunnels []string // CONNECT requests to a host that is not ours: refused
}

func newFake(t *testing.T, discovery map[string][]byte) *fake {
	f := &fake{t: t, apis: map[string]*httptest.Server{}, methods: map[string][]method{}, real: map[string]string{}}
	for name, doc := range discovery {
		var d map[string]any
		if err := json.Unmarshal(doc, &d); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sp, _ := d["servicePath"].(string)
		root, _ := d["rootUrl"].(string)
		f.real[name] = strings.TrimPrefix(root, "https://") + sp
		var ms []method
		collect(d, sp, &ms)
		sort.Slice(ms, func(i, j int) bool { return ms[i].literal > ms[j].literal })
		f.methods[name] = ms
		api := name
		f.apis[name] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.serve(api, w, r)
		}))
		t.Cleanup(f.apis[name].Close)
	}
	f.proxy = httptest.NewServer(http.HandlerFunc(f.serveProxy))
	t.Cleanup(f.proxy.Close)
	f.startInner(t)
	return f
}

// collect walks the resources of a discovery document. Paths are relative to
// servicePath; an upload goes to /upload/<servicePath><path>, which serve
// folds back to the same method.
func collect(node map[string]any, servicePath string, out *[]method) {
	if ms, ok := node["methods"].(map[string]any); ok {
		for _, v := range ms {
			m := v.(map[string]any)
			p, _ := m["path"].(string)
			var scopes []string
			for _, s := range asList(m["scopes"]) {
				scopes = append(scopes, s.(string))
			}
			patterns := map[string]string{}
			if ps, ok := m["parameters"].(map[string]any); ok {
				for name, v := range ps {
					if pat, ok := v.(map[string]any)["pattern"].(string); ok {
						patterns[name] = pat
					}
				}
			}
			re, lit := pathRegexp(servicePath+p, patterns)
			*out = append(*out, method{ID: m["id"].(string), HTTP: m["httpMethod"].(string), re: re, literal: lit, Scopes: scopes})
		}
	}
	if rs, ok := node["resources"].(map[string]any); ok {
		for _, v := range rs {
			collect(v.(map[string]any), servicePath, out)
		}
	}
}

func asList(v any) []any { l, _ := v.([]any); return l }

var param = regexp.MustCompile(`\{(\+?)([^}]+)\}`)

// pathRegexp turns "v4/spreadsheets/{spreadsheetId}/values/{range}" into a
// regexp: {x} is one segment, {+x} may hold slashes. Chat has many methods on
// the one path v1/{+name}; the pattern of the parameter in the discovery
// document (^spaces/[^/]+/messages/[^/]+$) tells them apart, as at Google.
func pathRegexp(p string, patterns map[string]string) (*regexp.Regexp, int) {
	var b strings.Builder
	lit, last := 0, 0
	for _, m := range param.FindAllStringSubmatchIndex(p, -1) {
		b.WriteString(regexp.QuoteMeta(p[last:m[0]]))
		lit += m[0] - last
		pat := strings.TrimSuffix(strings.TrimPrefix(patterns[p[m[4]:m[5]]], "^"), "$")
		if m[3] > m[2] && pat != "" && !strings.Contains(pat, "(") {
			b.WriteString(`(` + pat + `)`)
		} else if m[3] > m[2] {
			b.WriteString(`(.+)`)
		} else {
			b.WriteString(`([^/]+)`)
		}
		last = m[1]
	}
	b.WriteString(regexp.QuoteMeta(p[last:]))
	lit += len(p) - last
	return regexp.MustCompile(`^/` + b.String() + `$`), lit
}

func (f *fake) route(api, verb, path string) (method, []string, bool) {
	path = strings.TrimPrefix(path, "/upload")
	for _, m := range f.methods[api] {
		if m.HTTP != verb {
			continue
		}
		if sub := m.re.FindStringSubmatch(path); sub != nil {
			return m, sub[1:], true
		}
	}
	return method{}, nil, false
}

func (f *fake) record(h hit) {
	f.mu.Lock()
	f.hits = append(f.hits, h)
	f.mu.Unlock()
}

// Hits returns and forgets what was asked since the last call.
func (f *fake) Hits() []hit {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hits
	f.hits = nil
	return h
}

func (f *fake) Tunnels() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tunnels...)
}

// serveProxy is gws's HTTPS_PROXY. Plain requests for our own servers pass.
// A tunnel to a Google host of one of our APIs ends here, in TLS with the
// made-up authority gws trusts by SSL_CERT_FILE: the helpers that build
// their own URLs (gmail +triage, calendar +agenda) then reach the made-up
// Google too. A tunnel to anything else is written down and refused, so
// nothing ever leaves.
func (f *fake) serveProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect && f.intercept(w, r) {
		return
	}
	if r.Method == http.MethodConnect {
		f.mu.Lock()
		f.tunnels = append(f.tunnels, r.Host)
		f.mu.Unlock()
		http.Error(w, "gwsproof: no tunnel out", http.StatusForbidden)
		return
	}
	for _, s := range f.apis {
		if u, _ := url.Parse(s.URL); u.Host == r.URL.Host {
			httputil.NewSingleHostReverseProxy(u).ServeHTTP(w, r)
			return
		}
	}
	f.mu.Lock()
	f.tunnels = append(f.tunnels, r.URL.Host)
	f.mu.Unlock()
	http.Error(w, "gwsproof: not ours", http.StatusForbidden)
}

func (f *fake) serve(api string, w http.ResponseWriter, r *http.Request) {
	m, args, ok := f.route(api, r.Method, r.URL.Path)
	h := hit{Host: api, Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, ID: m.ID}
	rec := &statusWriter{ResponseWriter: w, code: 200, legacy: legacy[api]}
	defer func() { h.Status = rec.code; f.record(h) }()
	w = rec

	tok, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case !hasBearer || tok == "":
		unauthorized(w, "CREDENTIALS_MISSING")
		return
	case tokens[tok] == nil:
		// An old token and a wrong one get the same answer, as from Google.
		unauthorized(w, "ACCESS_TOKEN_EXPIRED")
		return
	}
	if !ok {
		apiError(w, 404, "NOT_FOUND", "notFound", "The requested URL was not found on this server.")
		return
	}
	if off := apiOff[tok]; off == api {
		// The project of the login has not switched this API on: Google says
		// so before it looks at the scopes.
		writeJSON(w, 403, map[string]any{"error": map[string]any{
			"code":    403,
			"message": "Gmail API has not been used in project 123456789012 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/gmail.googleapis.com/overview?project=123456789012 then retry. If you enabled this API recently, wait a few minutes for the action to propagate to our systems and retry.",
			"errors":  []any{map[string]any{"message": "Gmail API has not been used in project 123456789012 before or it is disabled.", "domain": "usageLimits", "reason": "accessNotConfigured", "extendedHelp": "https://console.developers.google.com"}},
			"status":  "PERMISSION_DENIED",
			"details": []any{map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "SERVICE_DISABLED", "domain": "googleapis.com",
				"metadata": map[string]any{"service": "gmail.googleapis.com", "consumer": "projects/123456789012"}}},
		}})
		return
	}
	if !allowed(tokens[tok], m.Scopes) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://accounts.google.com/", error="insufficient_scope", scope="`+strings.Join(m.Scopes, " ")+`"`)
		writeJSON(w, 403, map[string]any{"error": map[string]any{
			"code":    403,
			"message": "Request had insufficient authentication scopes.",
			"errors":  []any{map[string]any{"message": "Insufficient Permission", "domain": "global", "reason": "insufficientPermissions"}},
			"status":  "PERMISSION_DENIED",
			"details": []any{map[string]any{
				"@type":    "type.googleapis.com/google.rpc.ErrorInfo",
				"reason":   "ACCESS_TOKEN_SCOPE_INSUFFICIENT",
				"domain":   "googleapis.com",
				"metadata": map[string]any{"method": m.ID, "service": strings.SplitN(api, "_", 2)[0] + ".googleapis.com"},
			}},
		}})
		return
	}
	f.answer(m.ID, args, w, r)
}

func allowed(granted map[string]bool, scopes []string) bool {
	for _, s := range scopes {
		if granted[s] {
			return true
		}
	}
	return false
}

// legacy are the APIs on www.googleapis.com and their kin, whose errors
// still carry the old "errors" list beside "status" and "details". Docs,
// Sheets, Slides and Chat answer with "status" and "details" alone, and gws
// prints a different "reason" for them, so the fake keeps the difference.
var legacy = map[string]bool{"drive_v3": true, "gmail_v1": true, "calendar_v3": true}

type statusWriter struct {
	http.ResponseWriter
	code   int
	legacy bool
}

func (s *statusWriter) WriteHeader(c int) { s.code = c; s.ResponseWriter.WriteHeader(c) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	if sw, ok := w.(*statusWriter); ok && !sw.legacy {
		if m, ok := v.(map[string]any); ok {
			if e, ok := m["error"].(map[string]any); ok {
				delete(e, "errors")
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, code int, status, reason, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]any{
		"code": code, "message": msg, "status": status,
		"errors": []any{map[string]any{"message": msg, "domain": "global", "reason": reason}},
	}})
}

func unauthorized(w http.ResponseWriter, reason string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="https://accounts.google.com/", error="invalid_token"`)
	writeJSON(w, 401, map[string]any{"error": map[string]any{
		"code":    401,
		"message": "Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential.",
		"errors":  []any{map[string]any{"message": "Invalid Credentials", "domain": "global", "reason": "authError", "location": "Authorization", "locationType": "header"}},
		"status":  "UNAUTHENTICATED",
		"details": []any{map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": reason, "domain": "googleapis.com"}},
	}})
}

func fileJSON(f file) map[string]any {
	m := map[string]any{"kind": "drive#file", "id": f.ID, "name": f.Name, "mimeType": f.Mime}
	if f.Parent != "" {
		m["parents"] = []string{f.Parent}
	}
	return m
}

var (
	inParents    = regexp.MustCompile(`'([^']+)' in parents`)
	nameContains = regexp.MustCompile(`name contains '([^']*)'`)
	nameIs       = regexp.MustCompile(`name = '([^']*)'`)
	textContains = regexp.MustCompile(`fullText contains '([^']*)'`)
)

// answer serves the read methods the proof uses, the way Google does for the
// parts it shows; any other method that passed the scope check gets an empty
// object, so the table says it was allowed.
func (f *fake) answer(id string, args []string, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	notFound := func(what string) {
		apiError(w, 404, "NOT_FOUND", "notFound", "File not found: "+what+".")
	}
	switch id {
	case "drive.files.list":
		var out []any
		query := q.Get("q")
		for _, fl := range files {
			if m := inParents.FindStringSubmatch(query); m != nil && fl.Parent != m[1] {
				continue
			}
			if m := nameContains.FindStringSubmatch(query); m != nil && !strings.Contains(strings.ToLower(fl.Name), strings.ToLower(m[1])) {
				continue
			}
			if m := nameIs.FindStringSubmatch(query); m != nil && fl.Name != m[1] {
				continue
			}
			if m := textContains.FindStringSubmatch(query); m != nil && !strings.Contains(strings.ToLower(fl.Name+" "+fl.Text), strings.ToLower(m[1])) {
				continue
			}
			out = append(out, fileJSON(fl))
		}
		writeJSON(w, 200, map[string]any{"kind": "drive#fileList", "incompleteSearch": false, "files": out})
	case "drive.files.get":
		fl, ok := findFile(args[0])
		if !ok {
			notFound(args[0])
			return
		}
		if q.Get("alt") != "media" {
			writeJSON(w, 200, fileJSON(fl))
			return
		}
		switch fl.ID {
		case pdfID:
			w.Header().Set("Content-Type", "application/pdf")
			io.WriteString(w, pdfBytes)
		case docxID:
			w.Header().Set("Content-Type", mimeDocx)
			io.WriteString(w, docxBytes)
		default:
			apiError(w, 403, "PERMISSION_DENIED", "fileNotDownloadable", "Only files with binary content can be downloaded. Use Export with Docs Editors files.")
		}
	case "drive.files.export":
		fl, ok := findFile(args[0])
		if !ok {
			notFound(args[0])
			return
		}
		mt := q.Get("mimeType")
		switch {
		case fl.Mime == mimeDoc && (mt == "text/plain" || mt == "text/markdown"):
			w.Header().Set("Content-Type", mt)
			if mt == "text/markdown" {
				fmt.Fprint(w, "# Plan notes\n\n"+docText)
			} else {
				fmt.Fprint(w, docText)
			}
		case fl.Mime == mimeSheet && mt == "text/csv":
			w.Header().Set("Content-Type", mt)
			for _, row := range tabs["Costs"] { // Google exports the first tab alone
				fmt.Fprintln(w, strings.Join(row, ","))
			}
		case !strings.HasPrefix(fl.Mime, "application/vnd.google-apps."):
			apiError(w, 403, "PERMISSION_DENIED", "fileNotExportable", "Export only supports Docs Editors files.")
		default:
			apiError(w, 400, "INVALID_ARGUMENT", "badRequest", "The requested conversion is not supported.")
		}
	case "drive.drives.list":
		writeJSON(w, 200, map[string]any{"kind": "drive#driveList", "drives": []any{map[string]any{"kind": "drive#drive", "id": driveID, "name": "Team drive"}}})
	case "drive.comments.list":
		if _, ok := findFile(args[0]); !ok {
			notFound(args[0])
			return
		}
		// Drive v3 refuses comments.list without fields.
		if q.Get("fields") == "" {
			apiError(w, 400, "INVALID_ARGUMENT", "required", "The 'fields' parameter is required for this operation.")
			return
		}
		writeJSON(w, 200, map[string]any{"comments": []any{map[string]any{
			"id": "AAAAmadeup", "content": "Is March realistic?", "author": map[string]any{"displayName": "A Reviewer"},
			"quotedFileContent": map[string]any{"value": "ship the widget"}, "resolved": false,
		}}})
	case "docs.documents.get":
		if args[0] != docID {
			apiError(w, 404, "NOT_FOUND", "notFound", "Requested entity was not found.")
			return
		}
		writeJSON(w, 200, map[string]any{"documentId": docID, "title": "Plan notes", "body": map[string]any{"content": []any{
			map[string]any{"paragraph": map[string]any{"elements": []any{map[string]any{"textRun": map[string]any{"content": docText}}}}},
		}}})
	case "sheets.spreadsheets.get":
		if args[0] != sheetID {
			apiError(w, 404, "NOT_FOUND", "notFound", "Requested entity was not found.")
			return
		}
		writeJSON(w, 200, map[string]any{"spreadsheetId": sheetID, "properties": map[string]any{"title": "Budget"}, "sheets": []any{
			map[string]any{"properties": map[string]any{"sheetId": 0, "title": "Costs", "index": 0}},
			map[string]any{"properties": map[string]any{"sheetId": 1, "title": "Income", "index": 1}},
		}})
	case "sheets.spreadsheets.values.get", "sheets.spreadsheets.values.batchGet":
		if args[0] != sheetID {
			apiError(w, 404, "NOT_FOUND", "notFound", "Requested entity was not found.")
			return
		}
		ranges := q["ranges"]
		if id == "sheets.spreadsheets.values.get" {
			ranges = args[1:2]
		}
		var vrs []any
		for _, rg := range ranges {
			// The whole tab, whatever cells were named: enough to show the call.
			tab := strings.Trim(strings.SplitN(rg, "!", 2)[0], "'")
			rows, ok := tabs[tab]
			if !ok {
				apiError(w, 400, "INVALID_ARGUMENT", "badRequest", "Unable to parse range: "+rg)
				return
			}
			vrs = append(vrs, map[string]any{"range": rg, "majorDimension": "ROWS", "values": rows})
		}
		if id == "sheets.spreadsheets.values.get" {
			writeJSON(w, 200, vrs[0])
			return
		}
		writeJSON(w, 200, map[string]any{"spreadsheetId": sheetID, "valueRanges": vrs})
	case "slides.presentations.get":
		if args[0] != slidesID {
			apiError(w, 404, "NOT_FOUND", "notFound", "Requested entity was not found.")
			return
		}
		writeJSON(w, 200, map[string]any{"presentationId": slidesID, "title": "Kickoff deck", "slides": []any{
			map[string]any{"objectId": "p1", "pageElements": []any{map[string]any{"objectId": "t1", "shape": map[string]any{"text": map[string]any{
				"textElements": []any{map[string]any{"textRun": map[string]any{"content": "Kickoff\n"}}},
			}}}}},
		}})
	default:
		if !f.answerWorkspace(id, args, w, r) {
			writeJSON(w, 200, map[string]any{})
		}
	}
}

// pointAt writes the discovery documents into gws's cache with every URL on
// the made-up server.
func (f *fake) pointAt(t *testing.T, discovery map[string][]byte, cacheDir string) {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, doc := range discovery {
		var d map[string]any
		if err := json.Unmarshal(doc, &d); err != nil {
			t.Fatal(err)
		}
		root := f.apis[name].URL + "/"
		sp, _ := d["servicePath"].(string)
		d["rootUrl"], d["baseUrl"] = root, root+sp
		d["mtlsRootUrl"] = root
		b, _ := json.Marshal(d)
		if err := os.WriteFile(filepath.Join(cacheDir, name+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
