package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Folders of customize.yaml's files:, each served at its path to those who
// have files.get for it: GET /tool is its install.sh, /tool/<file> a file.

// folderAt is the folder a path is in, its name, and the file asked for.
func (g *Groups) folderAt(p string) (name string, f custom.Folder, file string, ok bool) {
	for name, f := range g.Config().Files {
		if p == f.Path {
			return name, f, "", true
		}
		if rest, in := strings.CutPrefix(p, f.Path+"/"); in {
			return name, f, rest, true
		}
	}
	return "", f, "", false
}

// getsFiles says a caller may download from a folder: an admin, or by an entry.
func (c *Caller) getsFiles(name string) bool {
	return !c.Own && c.Named && (c.Role == string(fleetapi.RoleAdmin) ||
		slices.ContainsFunc(c.rules(allow.FilesGet), func(r ruled) bool { return slices.Contains(r.Files, name) }))
}

// installMax bounds an install.sh, which is read whole.
const installMax = 1 << 20

var errNoFile = notFound{errors.New("no such file")}

// openPlain opens a plain file below dir's folder: no link on the way, no
// dot file, nothing that is not a file.
func openPlain(dir, folder, file string) (*os.File, os.FileInfo, error) {
	if strings.ContainsAny(file, "\\\x00") {
		return nil, nil, errNoFile
	}
	base, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer base.Close()
	at := folder
	for _, part := range append([]string{""}, strings.Split(file, "/")...) {
		if at != folder || part != "" {
			if part == "" || strings.HasPrefix(part, ".") {
				return nil, nil, errNoFile
			}
			at = path.Join(at, part)
		}
		if fi, err := base.Lstat(at); err != nil || !fi.IsDir() && !fi.Mode().IsRegular() {
			return nil, nil, errNoFile
		}
	}
	root, err := base.OpenRoot(folder) // a link made meanwhile leads nowhere out of the folder
	if err != nil {
		return nil, nil, errNoFile
	}
	defer root.Close()
	f, err := root.Open(file)
	if err != nil {
		return nil, nil, errNoFile
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil, errNoFile
	}
	return f, fi, nil
}

// fileTypes are the types files are served with; any other is bytes to keep.
// None is one a browser runs: a page from here would be fleetd's own to it.
var fileTypes = map[string]string{
	".sh": "text/x-shellscript; charset=utf-8", ".json": "application/json", ".gz": "application/gzip", ".tgz": "application/gzip",
	".zip": "application/zip", ".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg",
	".ps1": "text/plain; charset=utf-8", ".txt": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8",
	".yaml": "text/plain; charset=utf-8", ".yml": "text/plain; charset=utf-8", ".sha256": "text/plain; charset=utf-8",
}

// downloads is each login's open ones: each is a file and a connection of fleetd's.
var downloads held

// serveFolder answers a GET or HEAD of a folder's file; url is the address fleetd was asked at.
func (g *Groups) serveFolder(url string) func(http.ResponseWriter, *http.Request) (any, error) {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		name, folder, file, ok := g.folderAt(r.URL.Path)
		if !ok || !callerOf(r).getsFiles(name) { // it changed since
			return nil, forbidden{fmt.Errorf("%s may not use %s here", callerOf(r).Login, allow.FilesGet)}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return nil, badRequest{errors.New("files are read-only: GET or HEAD")}
		}
		leave, err := downloads.enter(callerOf(r).Login, "downloads")
		if err != nil {
			return nil, err
		}
		defer leave()
		install := file == ""
		if install {
			if r.URL.Path != folder.Path {
				return nil, errNoFile // a listing is what it would be
			}
			file = "install.sh"
		}
		f, fi, err := openPlain(filepath.Dir(g.Path), folder.Dir, file)
		if err != nil {
			if err != errNoFile {
				chatLog("files: %s: %v", name, err)
				err = errChatFailed
			}
			return nil, err
		}
		defer f.Close()
		var body io.ReadSeeker = f
		if install {
			b, err := io.ReadAll(io.LimitReader(f, installMax+1))
			if err != nil || len(b) > installMax {
				chatLog("files: %s's install.sh cannot be read, or is over %d bytes: %v", name, installMax, err)
				return nil, errChatFailed
			}
			body = bytes.NewReader(bytes.ReplaceAll(b, []byte("__BASE__"), []byte(url)))
		}
		kind := fileTypes[strings.ToLower(path.Ext(file))]
		if kind == "" {
			kind = "application/octet-stream"
		}
		h := w.Header()
		h.Set("Content-Type", kind)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, file, fi.ModTime(), body)
		return streamed{}, nil
	}
}
