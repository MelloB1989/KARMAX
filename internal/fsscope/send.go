package fsscope

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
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
	real, err := clean(path)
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

// neverSent is why a file may not be sent to anybody, or "".
func neverSent(real string, f io.ReaderAt) string {
	if secretName(real, f) {
		return "its name or folder is one that holds secrets"
	}
	var r SendRules
	if p := sendRules.Load(); p != nil {
		r = *p
	}
	home, _ := os.UserHomeDir()
	std := filepath.Join(home, ".karmax")
	data := cmp.Or(r.DataDir, std)
	for _, d := range append(append([]string{}, r.Never...), Load(data).Deny...) {
		if under(real, d) {
			return "the operator's settings keep it from being sent"
		}
	}
	wacli := cmp.Or(strings.TrimSpace(os.Getenv("WACLI_HOME")), filepath.Join(home, ".wacli"))
	sessions := append([]string{filepath.Join(data, "sessions"), filepath.Join(std, "sessions")}, r.Open...)
	for _, s := range sessions {
		if sessionState(real, s) {
			return "it is KARMAX's own state"
		}
	}
	open := append(sessions, filepath.Join(wacli, "media"), filepath.Join(wacli, "calls"))
	own := append(append(StandardDenies(data), r.Own...), data, std, wacli, "/proc")
	// The config file the daemon runs on (cmd/karmax/main.go).
	if b, err := os.ReadFile(filepath.Join(data, "config-path")); err == nil {
		own = append(own, string(b))
	}
	for _, d := range own {
		if !under(real, d) {
			continue
		}
		if !slices.ContainsFunc(open, func(o string) bool {
			// Only a folder further in opens anything.
			o, err := clean(o)
			return err == nil && under(real, o) && under(o, d) && !under(d, o)
		}) {
			return "it is KARMAX's own state or a program's stored sign-in"
		}
	}
	return ""
}

// sessionState reports whether a file under the sessions' folder is a session's
// brief or settings rather than something it made.
func sessionState(real, sessions string) bool {
	root, err := clean(sessions)
	if err != nil || !under(real, root) {
		return false
	}
	rel := filepath.ToSlash(real[min(len(root)+1, len(real)):])
	return sessionFile.MatchString(rel) && !sessionWorktree.MatchString(rel)
}

var (
	secretDir = regexp.MustCompile(`/(\.ssh|\.aws|\.azure|\.gnupg|\.kube|\.?gcloud|gogcli|\.?secrets|\.password-store|keyrings|keychains)/`)
	// A whole file name, so that "secrets-policy.pdf" is not one.
	secretFile = regexp.MustCompile(`^(` +
		`\.env([._-].*)?|\.envrc|.+\.env|id_(rsa|dsa|ecdsa|ed25519)[^.]*|` +
		`.+\.(pem|p12|pfx|jks|keystore|ppk|kdbx|token|secret)|` +
		`\.(netrc|npmrc|pypirc|pgpass|git-credentials|htpasswd|vault-token|credentials\.json|claude\.json|mcp\.json)|` +
		`(client[_-]?secret|service[_-]?account).*\.json|` +
		`(secrets?|credentials?|tokens?|api[_-]?keys?|access[_-]?tokens?|private[_-]?key)(\.(json|ya?ml|toml|txt|ini|conf|cfg))?|` +
		`auth\.json|kubeconfig|karmax\.ya?ml)$`)
	sessionFile     = regexp.MustCompile(`^(\.|[^/]+/(\.|(CLAUDE|AGENTS)\.md$))`)
	sessionWorktree = regexp.MustCompile(`^[^/]+/\.claude/worktrees/`)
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
	return secretDir.MatchString(path) || secretFile.MatchString(base)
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
)

// CheckFiles refuses a tool's input or a program's arguments when a file they
// name is never sent. wacli is set for WhatsApp's: its daemon opens the media
// itself, from its own working directory, and its list files name more media.
func CheckFiles(in any, wacli bool) error { return checkFiles("", in, wacli) }

func checkFiles(key string, in any, wacli bool) error {
	switch v := in.(type) {
	case string:
		return checkText(key, v, wacli)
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
			if err := checkText(name, val, wacli); err != nil {
				return err
			}
			if flag = ""; a != "" && a[0] == '-' && !joined {
				flag = a
			}
		}
	case []any:
		for _, e := range v {
			if err := checkFiles(key, e, wacli); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range v {
			if err := checkFiles(k, e, wacli); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkText is one value: a path, JSON that holds some, or a list of either.
func checkText(key, s string, wacli bool) error {
	s = strings.TrimSpace(s)
	if s == "" || (wordsKey.MatchString(key) && s[0] != '@') {
		return nil
	}
	media := wacli && mediaKey.MatchString(key)
	if media && !filepath.IsAbs(s) {
		return fmt.Errorf("give the full path of %s", s)
	}
	if info, err := os.Stat(s); media || (err == nil && info.Mode().IsRegular()) {
		f, err := OpenToSend(s)
		if err != nil {
			return err
		}
		defer f.Close()
		if !wacli || !listKey.MatchString(key) {
			return nil
		}
		b, err := io.ReadAll(f)
		if err != nil {
			return err
		}
		return checkText("", string(b), wacli)
	}
	var list any
	if (s[0] == '{' || s[0] == '[') && json.Unmarshal([]byte(s), &list) == nil {
		return checkFiles("", list, wacli)
	}
	sep := ","
	if strings.Contains(s, "\n") {
		sep = "\n"
	}
	if parts := strings.Split(s, sep); len(parts) > 1 {
		for _, part := range parts {
			if err := checkText("", part, wacli); err != nil {
				return err
			}
		}
	} else if k, val, ok := strings.Cut(s, "="); ok {
		return checkText(strings.TrimSpace(k), val, wacli)
	} else if s[0] == '@' {
		return checkText("", s[1:], wacli)
	}
	return nil
}
