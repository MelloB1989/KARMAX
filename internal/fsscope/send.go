package fsscope

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// What may leave this machine as a file. Every tool that sends or uploads a
// local file asks OpenToSend, or CheckFiles for the files its input names.

// ErrRefused marks a file that is never sent, as opposed to one that could not
// be read.
var ErrRefused = errors.New("refused")

// SendRules are the configured parts of the check.
type SendRules struct {
	DataDir string   // KARMAX's own directory
	Own     []string // KARMAX's own files elsewhere: a database, a log
	Open    []string // folders of generated files, sendable though inside DataDir
	Never   []string // what the operator added (karmax.never_send)
}

var sendRules atomic.Pointer[SendRules]

// SetSendRules replaces the configured rules.
func SetSendRules(r SendRules) { sendRules.Store(&r) }

// OpenToSend opens a local file that is about to be sent, or says why it never
// is. Every link is followed first, and the file judged is the one opened.
func OpenToSend(path string) (*os.File, error) {
	real, err := clean(resolve(path))
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", path)
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	why := neverSent(real, f)
	opened, _ := f.Stat()
	if now, _ := os.Lstat(real); !os.SameFile(opened, now) {
		why = "it changed while it was being checked"
	}
	if why == "" {
		return f, nil
	}
	f.Close()
	return nil, fmt.Errorf("%w: %s was not sent, because %s. Do not try another way; "+
		"tell the operator, who can send it themselves", ErrRefused, path, why)
}

// resolve is the file a tool would read for s: "~/", "$HOME/" and a file://
// URL are turned into a path. What the tool is given stays as it was.
func resolve(s string) string {
	if u, err := url.Parse(s); err == nil && u.Scheme == "file" && (u.Host == "" || u.Host == "localhost") {
		return u.Path
	}
	for _, h := range []string{"~/", "$HOME/", "${HOME}/"} {
		if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(s, h) {
			return filepath.Join(home, s[len(h):])
		}
	}
	return s
}

// neverSent is why a file may not be sent to anybody, or "". A hard link to a
// key under another name is a known limit: only names and places are judged.
func neverSent(real string, f io.ReaderAt) string {
	if secretName(real, f) {
		return "its name or folder is one that holds secrets"
	}
	j, why := newJudge()
	if why != "" {
		return why
	}
	return j.place(real)
}

// judge is the places no file is sent from, read once and cleaned, so that a
// folder's many files are judged without reading the settings again.
type judge struct {
	never, sessions, open, own []string
}

// newJudge reads the rules; why is set when they cannot be told.
func newJudge() (*judge, string) {
	var r SendRules
	if p := sendRules.Load(); p != nil {
		r = *p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil, "there is no home folder, so where secrets are kept cannot be told"
	}
	std := filepath.Join(home, ".karmax")
	data := cmp.Or(r.DataDir, std)
	var policy Policy
	if b, err := os.ReadFile(Path(data)); err == nil && json.Unmarshal(b, &policy) != nil || err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, Path(data) + " cannot be read, so the operator's settings cannot be told"
	}
	wacli := cmp.Or(strings.TrimSpace(os.Getenv("WACLI_HOME")), filepath.Join(home, ".wacli"))
	sessions := append([]string{filepath.Join(data, "sessions"), filepath.Join(std, "sessions"),
		filepath.Join(data, "src"), filepath.Join(std, "src")}, r.Open...)
	open := append(slices.Clone(sessions), filepath.Join(wacli, "media"), filepath.Join(wacli, "calls"))
	own := append(append(StandardDenies(data), r.Own...), data, std, wacli, "/proc")
	// The config file the daemon runs on (cmd/karmax/main.go).
	if b, err := os.ReadFile(filepath.Join(data, "config-path")); err == nil {
		own = append(own, string(b))
	}
	cleaned := func(ds []string) []string {
		var out []string
		for _, d := range ds {
			if c, err := clean(d); err == nil {
				out = append(out, c)
			}
		}
		return out
	}
	return &judge{never: cleaned(append(append([]string{}, r.Never...), policy.Deny...)),
		sessions: cleaned(sessions), open: cleaned(open), own: cleaned(own)}, ""
}

// place is why a file may not be sent for where it is, or "".
func (j *judge) place(real string) string {
	for _, d := range j.never {
		if within(real, d) {
			return "the operator's settings keep it from being sent"
		}
	}
	for _, s := range j.sessions {
		if sessionStateIn(real, s) {
			return "it is KARMAX's own state"
		}
	}
	for _, d := range j.own {
		if !within(real, d) {
			continue
		}
		if !slices.ContainsFunc(j.open, func(o string) bool {
			// Only a folder further in opens anything.
			return within(real, o) && within(o, d) && !within(d, o)
		}) {
			return "it is KARMAX's own state or a program's stored sign-in"
		}
	}
	return ""
}

// within is under for a dir that is clean already.
func within(path, dir string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		path, dir = strings.ToLower(path), strings.ToLower(dir)
	}
	if path == dir || dir == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(path, dir) && path[len(dir)] == filepath.Separator
}

// sessionState reports whether a file under the sessions' folder is a session's
// brief or settings rather than something it made.
func sessionState(real, sessions string) bool {
	root, err := clean(sessions)
	return err == nil && sessionStateIn(real, root)
}

// sessionStateIn is sessionState for a sessions' folder that is clean already.
func sessionStateIn(real, root string) bool {
	if !within(real, root) {
		return false
	}
	rel := filepath.ToSlash(real[min(len(root)+1, len(real)):])
	return sessionFile.MatchString(rel) && !sessionWorktree.MatchString(rel)
}

var (
	secretDir = regexp.MustCompile(`/(\.ssh|\.aws|\.azure|\.gnupg|\.kube|\.?gcloud|gogcli|\.?secrets|\.password-store|keyrings|keychains|\.config/(gh|rclone)|\.terraform\.d)/`)
	// A whole file name, so that "secrets-policy.pdf" is not one.
	secretFile = regexp.MustCompile(`^(` +
		`\.env([._-].*)?|\.envrc|.+\.env|id_(rsa|dsa|ecdsa|ed25519)[^.]*|` +
		`.+\.(pem|p12|pfx|jks|keystore|ppk|kdbx|token|secret)|` +
		`\.(netrc|npmrc|pypirc|pgpass|git-credentials|htpasswd|vault-token|credentials\.json|claude\.json|mcp\.json|my\.cnf|s3cfg)|` +
		`cookies(\.sqlite)?|login data( for account)?|web data|logins\.json|key[34]\.db|` + // browser profiles
		`(client[_-]?secret|service[_-]?account).*\.json|` +
		`(secrets?|credentials?|tokens?|api[_-]?keys?|access[_-]?tokens?|private[_-]?key)(\.(json|ya?ml|toml|txt|ini|conf|cfg))?|` +
		`auth\.json|kubeconfig|karmax\.ya?ml)$`)
	sessionFile     = regexp.MustCompile(`^(\.|[^/]+/(\.|(CLAUDE|AGENTS)\.md$))`)
	sessionWorktree = regexp.MustCompile(`^[^/]+/\.claude/worktrees/`)
	envTemplate     = regexp.MustCompile(`^\.env[._-](example|sample|template)$`)
	backupEnd       = regexp.MustCompile(`(\.(bak|old|orig|save|swp)|~)+$`)
)

// secretName reports whether a path has the shape of a secret's.
func secretName(path string, f io.ReaderAt) bool {
	path = strings.ToLower(filepath.ToSlash(path))
	base := backupEnd.ReplaceAllString(path[strings.LastIndex(path, "/")+1:], "")
	if strings.HasSuffix(base, ".key") {
		// A Keynote presentation has the same ending, and is a zip.
		head := make([]byte, 4)
		_, _ = f.ReadAt(head, 0)
		return string(head) != "PK\x03\x04"
	}
	return secretDir.MatchString(path) || secretFile.MatchString(base) && !envTemplate.MatchString(base)
}

// secretBaseLeast is the length of the shortest secret's name with no dot in
// it ("token"); a shorter word is no such name, and is not read further.
const secretBaseLeast = 5

// secretBase reports a bare file name that is a secret's by name alone.
func secretBase(name string) bool {
	base := backupEnd.ReplaceAllString(strings.ToLower(name), "")
	return secretFile.MatchString(base) && !envTemplate.MatchString(base)
}

// under reports whether path is dir or inside it.
func under(path, dir string) bool {
	dir, err := clean(dir)
	if err != nil {
		return false
	}
	for ; !same(path, dir); path = filepath.Dir(path) {
		if path == filepath.Dir(path) {
			return false
		}
	}
	return true
}

var (
	wordsKey = regexp.MustCompile(`(?i)^-*(text|body|message|content|caption|subject|query|title|reply|reply-text)$`)
	mediaKey = regexp.MustCompile(`(?i)^-*(media|media_?path|audio)$`)
	listKey  = regexp.MustCompile(`^--?(items|body)-file$`)
	// outKey is an output flag: its value is where a file is written, not
	// something sent.
	outKey = regexp.MustCompile(`(?i)^-*(o|out|output|out[-_]?(dir|file|path)|output[-_]?(dir|file|path)|dest|destination)$`)
)

// CheckFiles refuses a tool's input or a program's arguments when a file they
// name is never sent. wacli is set for WhatsApp's: its daemon opens the media
// itself, from its own working directory, and its list files name more media.
// Only regular files are checked: a folder or a bare word is passed on.
func CheckFiles(in any, wacli bool) error { return checkFiles("", in, mode{wacli: wacli}) }

// CheckSent is CheckFiles for a tool that sends what it is given, folders
// too: a folder named by an absolute path is looked through as well.
func CheckSent(in any) error { return checkFiles("", in, mode{dirs: true, sends: true}) }

// mode is how a tool's input is read: wacli for WhatsApp's, dirs for a tool
// that sends folders, sends for one that only sends (none of its keys is an
// output), long inside a value too long to be a path, where a bare word is a
// word and not looked up as a file.
type mode struct{ wacli, dirs, sends, long bool }

func checkFiles(key string, in any, m mode) error {
	switch v := in.(type) {
	case string:
		return checkText(key, v, m)
	case []string:
		flag := ""
		for _, a := range v {
			name, val, joined := strings.Cut(a, "=")
			switch {
			case len(a) < 2 || a[0] != '-':
				name, val = flag, a
			case !joined && a[1] != '-':
				name, val = a[:2], a[2:] // -f/path
			}
			if err := checkText(name, val, m); err != nil {
				return err
			}
			if flag = ""; a != "" && a[0] == '-' && !joined {
				flag = a
			}
		}
	case []any:
		for _, e := range v {
			if err := checkFiles(key, e, m); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range v {
			if err := checkFiles(k, e, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkText is one value: a path, JSON that holds some, or a list of either.
func checkText(key, s string, m mode) error {
	s = strings.TrimSpace(s)
	// An output flag names where a program writes, not what it sends; a tool
	// that sends has no such key, and every key of its input is read.
	if s == "" || !m.sends && outKey.MatchString(key) || (wordsKey.MatchString(key) && s[0] != '@') {
		return nil
	}
	media := m.wacli && mediaKey.MatchString(key)
	// In a long value a bare word is a word, unless its name is a secret's
	// ("id_rsa"): that is looked up, as a file in the working folder.
	if m.long && !media && !strings.ContainsAny(s, "/.") && !(m.wacli && strings.Contains(s, "=")) && (len(s) < secretBaseLeast || !secretBase(s)) {
		return nil
	}
	if media && !filepath.IsAbs(s) {
		return fmt.Errorf("give the full path of %s", s)
	}
	p := resolve(s)
	if info, err := os.Stat(p); media || (err == nil && info.Mode().IsRegular()) {
		f, err := OpenToSend(p)
		if err != nil {
			return err
		}
		defer f.Close()
		if !m.wacli || !listKey.MatchString(key) {
			return nil
		}
		b, err := io.ReadAll(f)
		if err != nil {
			return err
		}
		return checkText("", string(b), m)
	} else if err == nil && info.IsDir() && m.dirs && filepath.IsAbs(p) {
		return checkDir(p)
	}
	var list any
	if (s[0] == '{' || s[0] == '[') && json.Unmarshal([]byte(s), &list) == nil {
		return checkFiles("", list, m)
	}
	sep := ","
	if strings.Contains(s, "\n") {
		sep = "\n"
	}
	m.long = m.long || len(s) > 4096
	if parts := strings.Split(s, sep); len(parts) > 1 {
		for _, part := range parts {
			if err := checkText("", part, m); err != nil {
				return err
			}
		}
	} else if k, val, ok := strings.Cut(s, "="); ok {
		return checkText(strings.TrimSpace(k), val, m)
	} else if s[0] == '@' {
		return checkText("", s[1:], m)
	}
	return nil
}

// Limits of looking through a folder that is sent. Over either it is refused,
// as nothing can be said of what it holds.
var (
	dirMost = 20000
	dirTime = 3 * time.Second
)

// checkDir refuses a folder that is, or lies in, a place no file is sent
// from, or holds one at any depth. One with more than dirMost entries, or that
// takes longer than dirTime to look through, is refused. A ".key" in it is
// judged by name only.
func checkDir(dir string) error {
	root, err := clean(dir)
	if err != nil {
		return err
	}
	if why := neverSent(filepath.Join(root, "x"), strings.NewReader("")); why != "" {
		return fmt.Errorf("%w: %s was not sent, because it holds %s, and %s", ErrRefused, dir, dir, why)
	}
	j, why := newJudge()
	if why != "" {
		return fmt.Errorf("%w: %s was not sent, because %s", ErrRefused, dir, why)
	}
	n, until := 0, time.Now().Add(dirTime)
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n > dirMost || n%256 == 0 && time.Now().After(until) {
			return fmt.Errorf("%w: %s was not sent, because it is too large to check for secrets (more than %d files, or more than %v); send the files themselves, or a smaller folder", ErrRefused, dir, dirMost, dirTime)
		}
		// The walk does not follow links, so a path in it is real but for a
		// link at its end, which is followed here.
		real, isDir := p, d.IsDir()
		if d.Type()&fs.ModeSymlink != 0 {
			r, err := clean(p)
			info, e := os.Stat(r)
			if err != nil || e != nil {
				return nil
			}
			real, isDir = r, info.IsDir()
		}
		if isDir {
			real = filepath.Join(real, "x") // as a file in it would be
		}
		why := j.place(real)
		if secretName(real, strings.NewReader("")) {
			why = "its name or folder is one that holds secrets"
		}
		if why != "" {
			return fmt.Errorf("%w: %s was not sent, because it holds %s, and %s", ErrRefused, dir, p, why)
		}
		return nil
	})
}
