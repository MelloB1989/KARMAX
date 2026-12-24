package fsscope

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// What may leave this machine as a file. Every tool that sends or uploads a
// local file asks OpenToSend (or goes through an Outgoing, which does).

// ErrRefused marks a file that may not be sent, as opposed to one that could
// not be read.
var ErrRefused = errors.New("refused, this file was not sent")

// SendRules are the configured parts of the check.
type SendRules struct {
	DataDir string // KARMAX's own directory
	// Generated is where KARMAX's sessions make their files, when it is not the
	// "sessions" folder of its directory: sendable though it lies inside one.
	Generated string
	Own       []string // other files of KARMAX's own: a database or log elsewhere
	Never     []string // what the operator added (karmax.never_send)
}

var (
	sendMu    sync.RWMutex
	sendRules SendRules
)

// SetSendRules replaces the configured rules.
func SetSendRules(r SendRules) {
	sendMu.Lock()
	defer sendMu.Unlock()
	sendRules = r
}

type otherKey struct{}

// other is a turn somebody other than the operator started.
type other struct {
	chat  string
	since time.Time
	mu    sync.Mutex
	made  map[string]bool
}

// WithOther marks ctx as a turn that somebody other than the operator started,
// in chat (empty when it came from no chat), at since.
func WithOther(ctx context.Context, chat string, since time.Time) context.Context {
	return context.WithValue(ctx, otherKey{}, &other{chat: chat, since: since.Truncate(time.Second), made: map[string]bool{}})
}

// SameTurn carries from's mark over to work detached from it.
func SameTurn(to, from context.Context) context.Context {
	if o, ok := from.Value(otherKey{}).(*other); ok {
		return context.WithValue(to, otherKey{}, o)
	}
	return to
}

// Made records a file KARMAX wrote whole in this turn.
func Made(ctx context.Context, path string) {
	o, _ := ctx.Value(otherKey{}).(*other)
	if real, err := clean(path); o != nil && err == nil {
		o.mu.Lock()
		o.made[real] = true
		o.mu.Unlock()
	}
}

// OpenToSend opens a local file that is about to be sent, or says why it may
// not be. real is its path with every link followed; send what f reads, since
// the path may be pointed elsewhere afterwards.
func OpenToSend(ctx context.Context, path string) (f *os.File, real string, err error) {
	path = expand(path)
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%s is not a file", path)
	}
	if f, err = os.Open(path); err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			f.Close()
			f = nil
		}
	}()
	if real, err = filepath.Abs(path); err != nil {
		return
	}
	if real, err = filepath.EvalSymlinks(real); err != nil {
		return
	}
	opened, err := f.Stat()
	if err != nil {
		return
	}
	// The file that was opened is the one whose path is judged.
	if named, serr := os.Lstat(real); serr != nil || !os.SameFile(opened, named) {
		err = fmt.Errorf("%w: %s changed while it was being checked", ErrRefused, path)
		return
	}
	err = maySend(ctx, real, opened, f)
	return
}

func maySend(ctx context.Context, real string, info os.FileInfo, f io.ReaderAt) error {
	sendMu.RLock()
	r := sendRules
	sendMu.RUnlock()

	secret := fmt.Errorf("%w: %s holds secrets or KARMAX's own state, which is never sent to anybody. "+
		"Do not try another way; say that it cannot be sent", ErrRefused, filepath.Base(real))
	if secretName(real, f) {
		return secret
	}
	home, _ := os.UserHomeDir()
	std := filepath.Join(home, ".karmax")
	data := r.DataDir
	if data == "" {
		data = std
	}
	wacli := strings.TrimSpace(os.Getenv("WACLI_HOME"))
	if wacli == "" {
		wacli = filepath.Join(home, ".wacli")
	}
	received := filepath.Join(wacli, "media")

	never := append(append([]string{"/proc", "/sys", "/dev"}, r.Never...), Load(data).Deny...)
	for _, d := range append(never, r.Own...) {
		if under(real, d) {
			return secret
		}
	}
	inGenerated := false
	var open string // the folder of KARMAX's own that real may be sent from
	for _, g := range []string{r.Generated, filepath.Join(data, "sessions"), filepath.Join(std, "sessions")} {
		if under(real, g) {
			inGenerated, open = true, g
			if sessionState(real, g) {
				return secret
			}
		}
	}
	if under(real, received) {
		open = received
	}
	if open != "" {
		if open, _ = clean(expand(open)); open == "" {
			return secret
		}
	}
	own := append(StandardDenies(data), StandardDenies("")...)
	// The file naming the config the daemon runs on (cmd/karmax/main.go).
	if b, err := os.ReadFile(filepath.Join(data, "config-path")); err == nil {
		own = append(own, strings.TrimSpace(string(b)))
	}
	for _, d := range append(own, data, std, wacli) {
		if under(real, d) && (open == "" || !under(open, d)) {
			return secret
		}
	}

	o, _ := ctx.Value(otherKey{}).(*other)
	if o == nil {
		return nil
	}
	o.mu.Lock()
	made := o.made[real]
	o.mu.Unlock()
	// wacli keeps what a chat received in a folder named after the chat.
	chat := strings.NewReplacer("@", "_", "/", "_", "\\", "_", ":", "_", " ", "_").Replace(o.chat)
	if made || (inGenerated && !info.ModTime().Before(o.since)) ||
		(strings.Trim(chat, ".") != "" && under(real, filepath.Join(received, chat))) {
		return nil
	}
	return fmt.Errorf("%w: somebody other than the operator started this turn, so it can only send files that "+
		"came in through that chat or that you made in this turn. Do not try another way; the operator can "+
		"still ask for %s to be sent", ErrRefused, filepath.Base(real))
}

// sessionState reports whether a file in the sessions' folder is the session's
// own rather than something it made: its brief, and anything hidden.
func sessionState(real, generated string) bool {
	root, err := clean(generated)
	if err != nil {
		return true
	}
	rel, err := filepath.Rel(root, real)
	if err != nil {
		return true
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	base := filepath.Base(real)
	return strings.EqualFold(base, "CLAUDE.md") || strings.EqualFold(base, "AGENTS.md")
}

var (
	secretDirs = map[string]bool{
		".ssh": true, ".aws": true, ".azure": true, ".gnupg": true, ".kube": true, "gcloud": true,
		".gcloud": true, "gogcli": true, "secrets": true, ".secrets": true, ".password-store": true,
		"keyrings": true, "keychains": true,
	}
	secretFile = regexp.MustCompile(`^(` +
		`\.env([._-].*)?|\.envrc|.+\.env|` +
		`id_(rsa|dsa|ecdsa|ed25519).*|` +
		`.+\.(pem|p12|pfx|jks|keystore|ppk|kdbx|token|secret)|` +
		`\.(netrc|npmrc|pypirc|pgpass|git-credentials|htpasswd|vault-token|credentials\.json|claude\.json|mcp\.json)|` +
		`(client[_-]?secret|service[_-]?account).*\.json|` +
		`(secrets?|credentials?|tokens?|api[_-]?keys?|access[_-]?tokens?|private[_-]?key)(\.(json|ya?ml|toml|txt|ini|conf|cfg))?|` +
		`auth\.json|kubeconfig|karmax\.ya?ml)$`)
	backup = regexp.MustCompile(`(\.(bak|old|orig|save|swp)|~)+$`)
)

// secretName reports whether a path has the shape of a secret's.
func secretName(real string, f io.ReaderAt) bool {
	real = strings.ToLower(filepath.ToSlash(real))
	dir, base := real[:strings.LastIndex(real, "/")+1], real[strings.LastIndex(real, "/")+1:]
	for _, part := range strings.Split(dir, "/") {
		if secretDirs[part] {
			return true
		}
	}
	base = backup.ReplaceAllString(base, "")
	if strings.HasSuffix(base, ".key") {
		// A Keynote presentation has the same ending, and is a zip.
		head := make([]byte, 4)
		_, _ = f.ReadAt(head, 0)
		return string(head) != "PK\x03\x04"
	}
	return secretFile.MatchString(base) && !strings.HasSuffix(base, ".pub")
}

// under reports whether path is dir or inside it.
func under(path, dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	dir, err := clean(expand(dir))
	if err != nil {
		return false
	}
	for p := path; ; p = filepath.Dir(p) {
		if same(p, dir) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}

func expand(path string) string {
	path = strings.TrimSpace(path)
	if home, err := os.UserHomeDir(); err == nil && (path == "~" || strings.HasPrefix(path, "~/")) {
		return filepath.Join(home, path[1:])
	}
	return path
}

// IsFile reports whether s names a file on this machine.
func IsFile(s string) bool {
	info, err := os.Stat(expand(s))
	return err == nil && info.Mode().IsRegular()
}

// Outgoing holds what one call sends through a program that takes a path. The
// program gets a private copy of the file that was checked, so nothing can be
// put in its place; Close removes the copies once the program is done.
type Outgoing struct{ dirs []string }

// Add checks a file and returns the path to hand over.
func (o *Outgoing) Add(ctx context.Context, path string) (string, error) {
	f, real, err := OpenToSend(ctx, path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	dir, err := os.MkdirTemp("", "karmax-send-*")
	if err != nil {
		return "", err
	}
	o.dirs = append(o.dirs, dir)
	// Under the name it was asked for by: the recipient sees it.
	name := filepath.Base(expand(path))
	if name == "." || name == string(filepath.Separator) {
		name = filepath.Base(real)
	}
	copied := filepath.Join(dir, name)
	w, err := os.OpenFile(copied, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if _, err = io.Copy(w, f); err != nil {
		w.Close()
		return "", err
	}
	return copied, w.Close()
}

// Close removes the copies.
func (o *Outgoing) Close() {
	for _, d := range o.dirs {
		_ = os.RemoveAll(d)
	}
}
