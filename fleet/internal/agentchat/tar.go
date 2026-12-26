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
	"slices"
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

// keyShapes are what a secret looks like in a file's text.
var keyShapes = []struct {
	what string
	is   *regexp.Regexp
}{
	{"a private key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`)},
	{"a key of AWS", regexp.MustCompile(`AKIA[0-9A-Z]{16}\b`)},
	{"a key of AWS", regexp.MustCompile(`ASIA[0-9A-Z]{16}\b`)},
	{"a token of GitHub", regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{36}`)},
	{"a token of GitHub", regexp.MustCompile(`github_pat_[A-Za-z0-9_]{60}`)},
	{"a key of Anthropic", regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20}`)},
	{"a token of Slack", regexp.MustCompile(`xox[abeoprs]-[A-Za-z0-9-]{20}`)},
	{"a token of Slack", regexp.MustCompile(`xapp-[0-9]-[A-Za-z0-9-]{20}`)},
	{"a web hook of Slack", regexp.MustCompile(`hooks\.slack\.com/services/T[A-Z0-9]+/B[A-Z0-9]+/[A-Za-z0-9]{16}`)},
	{"a key of Google", regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`)},
	{"a key of Google", regexp.MustCompile(`GOCSPX-[0-9A-Za-z_-]{20}`)},
}

// urlPassword is the password in a URL: one of placeholders, or with a variable in it, is none.
var (
	urlPassword  = regexp.MustCompile("://[^\\s:/@\"'`<>]*:([^\\s/@\"'`]+)@")
	placeholders = regexp.MustCompile("(?i)^(pass(word|wd)?|pwd|pw|secret|token|key|postgres|guest|x+|\\*+|\\.+)$|change_?-?me|example|placeholder|your|[${}<>%]")
)

// rows is a table's data in SQL. A schema and a migration have none, or make
// theirs with a SELECT.
var rows = regexp.MustCompile(`(?im)^\s*INSERT\s+(IGNORE\s+)?INTO\b[^;]*?\bVALUES\b|^\s*COPY\s[^;]*\bFROM\s+stdin\b`)

// maxSQL is how large a schema is at most: a larger .sql is a dump.
const maxSQL = 1 << 20

// secretIn is what of a secret a file has in its text, "" for nothing.
func secretIn(name string, b []byte) string {
	if bytes.IndexByte(b, 0) >= 0 { // UTF-16 too
		b = bytes.ReplaceAll(b, []byte{0}, nil)
	}
	if strings.EqualFold(path.Ext(name), ".sql") && (len(b) > maxSQL || rows.Match(b)) {
		return "a database's data"
	}
	for _, k := range keyShapes {
		for _, m := range k.is.FindAll(b, -1) {
			if !bytes.HasSuffix(m, []byte("EXAMPLE")) { // as in AWS's own documents
				return k.what
			}
		}
	}
	for _, m := range urlPassword.FindAllSubmatch(b, -1) {
		if !placeholders.Match(m[1]) {
			return "a URL with a password"
		}
	}
	return ""
}

// dataFiles are the endings of files that hold values, not code; "" is none.
var dataFiles = []string{"", ".json", ".yaml", ".yml", ".env", ".txt", ".ini", ".conf", ".properties"}

// secretData says a file is data with secret in its path: secrets.yaml, and not SecretField.tsx.
func secretData(name string) bool {
	name = strings.ToLower(name)
	return strings.Contains(name, "secret") && slices.Contains(dataFiles, path.Ext(name))
}

// maxFile bounds one file of a checkout: what is larger is no text to read.
const maxFile = 8 << 20

// Excluded says a list of patterns leaves a file out: by its name, or by its
// path or any folder on it, in any case of letters. A pattern of several parts
// counts at any depth.
func Excluded(list []string, name string) bool {
	name = strings.ToLower(name)
	for _, p := range list {
		p = strings.ToLower(p)
		for at := name; at != "." && at != "/" && at != ""; at = path.Dir(at) {
			parts := strings.Split(at, "/")
			if n := strings.Count(p, "/") + 1; n <= len(parts) {
				if ok, _ := path.Match(p, strings.Join(parts[len(parts)-n:], "/")); ok {
					return true
				}
			}
		}
	}
	return false
}

// checkout writes a repo's plain files under cwd/<repo>: no links, no .git,
// nothing the profile excludes, and no file with a secret in it.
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
			Excluded([]string{".git"}, name) || Excluded(exclude, name) || secretData(name) {
			continue
		}
		b, err := io.ReadAll(in)
		if err != nil {
			return at, err
		}
		if what := secretIn(name, b); what != "" {
			m.Log("chat: %s of repo %s has %s in it: it is left out of the checkout", strconv.QuoteToASCII(name), repo, what)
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
