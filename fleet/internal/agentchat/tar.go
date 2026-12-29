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
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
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
		b = slices.DeleteFunc(slices.Clone(b), func(c byte) bool { return c == 0 }) // ReplaceAll takes a second for each 5 MB of them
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

// secretData says a file is data with secret or credentials in its path:
// secrets.yaml and .git-credentials, and not SecretField.tsx.
func secretData(name string) bool {
	name = strings.ToLower(name)
	ext := path.Ext(name)
	if ext == path.Base(name) { // .git-credentials has a name and no ending
		ext = ""
	}
	return (strings.Contains(name, "secret") || strings.Contains(name, "credentials")) && slices.Contains(dataFiles, ext)
}

// examples are the endings of files that show what a secret file looks like:
// the rules for names let them pass, those for texts do not.
var examples = []string{".example", ".sample", ".template"}

// leftOut says a file's name keeps it out of a checkout; own is the profile's exclude.
func leftOut(own []string, name string) bool {
	return Excluded([]string{".git"}, name) || Excluded(own, name) ||
		!slices.Contains(examples, strings.ToLower(path.Ext(name))) && (Excluded(custom.DefaultExclude, name) || secretData(name))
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
// nothing the profile excludes, and no file with a secret in it. commitFile is
// there beside them.
func (m *Manager) checkout(ctx context.Context, repo string, exclude []string, w io.Writer) (Commit, error) {
	return m.checkoutIn(ctx, repo, exclude, w, nil)
}

// bounds are what a checkout may still have.
type bounds struct {
	bytes int64
	files int
}

// checkoutIn is a checkout within bounds, nil for none, or ErrTooBig.
func (m *Manager) checkoutIn(ctx context.Context, repo string, exclude []string, w io.Writer, left *bounds) (Commit, error) {
	f, err := os.CreateTemp("", "fleet-repo-*.tar")
	if err != nil {
		return Commit{}, err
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
	about := at.file(repo)
	if err := out.WriteHeader(&tar.Header{Name: path.Join("cwd", repo, commitFile), Mode: 0o644, Size: int64(len(about)), ModTime: at.At}); err != nil {
		return at, err
	}
	if _, err := io.WriteString(out, about); err != nil {
		return at, err
	}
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
			isCommitFile(name) || leftOut(exclude, name) {
			continue
		}
		b, err := io.ReadAll(in)
		if err != nil {
			return at, err
		}
		if left != nil && left.bytes < int64(len(b)) { // before the look for secrets, which takes the time
			return at, ErrTooBig
		}
		if what := secretIn(name, b); what != "" {
			m.Log("chat: %s of repo %s has %s in it: it is left out of the checkout", strconv.QuoteToASCII(name), repo, what)
			continue
		}
		if left != nil {
			if left.bytes, left.files = left.bytes-int64(len(b)), left.files-1; left.bytes < 0 || left.files < 0 {
				return at, ErrTooBig
			}
		}
		if err := out.WriteHeader(&tar.Header{Name: path.Join("cwd", repo, name), Mode: 0o644, Size: int64(len(b)), ModTime: h.ModTime}); err != nil {
			return at, err
		}
		if _, err := out.Write(b); err != nil {
			return at, err
		}
	}
}

// FirstLine is a README's title, or its first words: one line that can be
// shown, of at most n characters, and "" for one with a secret in it.
func FirstLine(text string, n int) string {
	for l := range strings.Lines(text) {
		l = strings.Join(strings.FieldsFunc(l, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
		l = strings.TrimSpace(strings.TrimLeft(l, "#=-*> "))
		if l == "" || l[0] == '<' || l[0] == '[' || l[0] == '!' { // a picture or a badge
			continue
		}
		if secretIn("README.md", []byte(l)) != "" {
			return ""
		}
		if r := []rune(l); len(r) > n {
			l = string(r[:n]) + "…"
		}
		return l
	}
	return ""
}
