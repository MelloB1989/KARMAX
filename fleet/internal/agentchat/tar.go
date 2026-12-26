package agentchat

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// oneFile writes a file as a tar of its own; others may follow it (tar -i).
func oneFile(w io.Writer, name, text string) error {
	t := tar.NewWriter(w)
	if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(text))}); err != nil {
		return err
	}
	if _, err := io.WriteString(t, text); err != nil {
		return err
	}
	return t.Close()
}

// keyBlock is a private key in a file's text.
var keyBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`)

// maxFile bounds one file of a checkout: what is larger is no text to read.
const maxFile = 8 << 20

// Excluded says a list of patterns leaves a file out: by its name, or by its
// path or any folder on it, in any case of letters.
func Excluded(list []string, name string) bool {
	name = strings.ToLower(name)
	for _, p := range list {
		p = strings.ToLower(p)
		for at := name; at != "." && at != "/" && at != ""; at = path.Dir(at) {
			if ok, _ := path.Match(p, path.Base(at)); ok {
				return true
			}
			if ok, _ := path.Match(p, at); ok {
				return true
			}
		}
	}
	return false
}

// checkout writes a repo's plain files under cwd/<repo>: no links, no .git,
// nothing the profile excludes, and no file with a private key in it.
func (m *Manager) checkout(ctx context.Context, repo string, exclude []string, w io.Writer) (time.Time, error) {
	f, err := os.CreateTemp("", "fleet-repo-*.tar")
	if err != nil {
		return time.Time{}, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	at, err := m.Archive(ctx, repo, f)
	if err != nil {
		return at, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return at, err
	}
	in, out := tar.NewReader(f), tar.NewWriter(w)
	for {
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			return at, out.Close()
		}
		if err != nil {
			return at, err
		}
		name := path.Clean(h.Name)
		if h.Typeflag != tar.TypeReg || h.Size > maxFile || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") ||
			Excluded([]string{".git"}, name) || Excluded(exclude, name) {
			continue
		}
		b, err := io.ReadAll(in)
		if err != nil {
			return at, err
		}
		if keyBlock.Match(b) || keyBlock.Match(bytes.ReplaceAll(b, []byte{0}, nil)) { // UTF-16 too
			m.Log("chat: %s of repo %s has a private key in it: it is left out of the checkout", strconv.QuoteToASCII(name), repo)
			continue
		}
		if err := out.WriteHeader(&tar.Header{Name: path.Join("cwd", repo, name), Mode: 0o644, Size: int64(len(b)), ModTime: h.ModTime}); err != nil {
			return at, err
		}
		if _, err := out.Write(b); err != nil {
			return at, err
		}
	}
}
