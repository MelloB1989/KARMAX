package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const fileGroups = `groups:
  developers:
    logins: [ada@example.com, ram@example.com]
    allow: [{api: files.get, files: [tool]}]
  staff:
    domain: example.org
    allow: [{api: files.get, files: [other]}, {api: tasks.view}]
files:
  tool: {dir: tool-files, path: /tool}
  other: {dir: other-files, path: /other}
`

func newFileRig(t *testing.T) *memberRig {
	m := newMemberRig(t, memberGroups)
	dir := filepath.Dir(m.file)
	for _, d := range []string{"tool-files/sub", "other-files"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	for name, text := range map[string]string{"tool-files/install.sh": "curl __BASE__/tool/app.tgz # __BASE__\n", "tool-files/app.tgz": "0123456789",
		"tool-files/page.html": "<script>1</script>", "tool-files/.env": secretWords, "tool-files/sub/a.txt": "deep", "tool-files/sub/.git": secretWords,
		"other-files/x": secretWords, "outside.txt": secretWords} {
		os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
	}
	os.Symlink("../outside.txt", filepath.Join(dir, "tool-files/link"))
	os.Symlink("/etc", filepath.Join(dir, "tool-files/etc"))
	os.Symlink("app.tgz", filepath.Join(dir, "tool-files/inside-link"))
	syscall.Mkfifo(filepath.Join(dir, "tool-files/pipe"), 0o600)
	m.write(fileGroups)
	return m
}

func TestAFolderOfFiles(t *testing.T) {
	t.Parallel()
	m := newFileRig(t)
	if b := m.do(adaIP, "GET", "/tool", "").Body.String(); b != "curl http://100.64.0.1:7878/tool/app.tgz # http://100.64.0.1:7878\n" {
		t.Errorf("install.sh: %q", b)
	}
	for path, kind := range map[string]string{"/tool/app.tgz": "application/gzip", "/tool/page.html": "application/octet-stream", "/tool/sub/a.txt": "text/plain; charset=utf-8", "/tool": "text/x-shellscript; charset=utf-8"} {
		rec := m.do(adaIP, "GET", path, "")
		if rec.Code != 200 || rec.Header().Get("Content-Type") != kind || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %v", path, rec.Code, rec.Header())
		}
	}
	for _, path := range []string{"/tool/", "/tool/link", "/tool/etc/passwd", "/tool/inside-link", "/tool/.env", "/tool/sub", "/tool/sub/", "/tool/sub/.git", "/tool/pipe",
		"/tool/none", "/tool/%2e%2e/outside.txt", "/tool/..%2foutside.txt", "/tool/sub%2f..%2f..%2foutside.txt", "/tool/%2fetc%2fpasswd", "/tool/a%00b", "/tool/..%5coutside.txt", "/tool/app.tgz/"} {
		if rec := m.do(adaIP, "GET", path, ""); rec.Code != 404 && rec.Code != 403 && rec.Code != 307 || strings.Contains(rec.Body.String(), secretWords) || strings.Contains(rec.Body.String(), "app.tgz\n") {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	m.codes(adaIP, map[string]int{"POST /tool": 400, "DELETE /tool/app.tgz": 400, "GET /other/x": 403, "GET /toolbox": 403, "GET /tools": 403})
	m.codes(bobIP, map[string]int{"GET /other/x": 200, "GET /tool": 403, "GET /tool/app.tgz": 403})
	m.codes(ramIP, map[string]int{"GET /tool/app.tgz": 200}) // a guest's tag and a group
	m.codes(opIP, map[string]int{"GET /tool/app.tgz": 200, "GET /other/x": 200})
	for _, ip := range []string{eveIP, sharedIP, outIP, friendIP, robotIP} {
		if rec := m.do(ip, "GET", "/tool/app.tgz", ""); rec.Code == 200 {
			t.Errorf("%s downloads", ip)
		}
	}
	if rec := do(t, m.api, "GET", "/tool", "full", ""); rec.Code == 200 {
		t.Error("the token's listener serves it")
	}
	if u := m.f.uses[0]; u.API != "files.get" || u.Route != "GET /tool" || !u.Allowed {
		t.Errorf("logged %+v", u)
	}

	ask := func(method string, head map[string]string, host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://100.64.0.1:7878/tool/app.tgz", nil)
		r.RemoteAddr = adaIP + ":1"
		if host != "" {
			r.Host = host
		}
		for k, v := range head {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, r)
		return rec
	}
	if rec := ask("GET", map[string]string{"Range": "bytes=2-4"}, ""); rec.Code != 206 || rec.Body.String() != "234" {
		t.Errorf("a range: %d %q", rec.Code, rec.Body)
	}
	if rec := ask("HEAD", nil, ""); rec.Code != 200 || rec.Body.Len() > 0 || rec.Header().Get("Content-Length") != "10" {
		t.Errorf("HEAD: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	if rec := ask("GET", nil, "evil.example.net"); rec.Code == 200 {
		t.Error("a page of another name downloads")
	}
	if rec := ask("GET", map[string]string{"Origin": "http://evil.example.net"}, ""); rec.Code != 403 {
		t.Errorf("a web page downloads: %d", rec.Code)
	}
	os.Rename(filepath.Join(filepath.Dir(m.file), "tool-files"), filepath.Join(filepath.Dir(m.file), "was")) // the folder itself becomes a link
	os.Symlink("was", filepath.Join(filepath.Dir(m.file), "tool-files"))
	if rec := m.do(adaIP, "GET", "/tool/app.tgz", ""); rec.Code == 200 {
		t.Error("a folder that is a link is served")
	}
	m.write(strings.Replace(fileGroups, "ada@example.com, ", "", 1))
	if rec := m.do(adaIP, "GET", "/tool", ""); rec.Code != 403 {
		t.Errorf("after the right went: %d", rec.Code)
	}
}
