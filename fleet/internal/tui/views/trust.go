package views

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Trust is the command views the operator has allowed on this machine, by
// CommandHash, one per line in a file. A view from a project's repo is
// untrusted until then: its command does not run.
type Trust struct {
	path string
	mu   sync.Mutex
	ok   map[string]bool
}

// OpenTrust reads the allowed hashes at path; a missing file allows none.
func OpenTrust(path string) *Trust {
	t := &Trust{path: path, ok: map[string]bool{}}
	b, err := os.ReadFile(path)
	if err != nil {
		return t
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if h := strings.TrimSpace(sc.Text()); h != "" {
			t.ok[h] = true
		}
	}
	return t
}

// Trusted reports whether the operator allowed hash.
func (t *Trust) Trusted(hash string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ok[hash]
}

// Allow records hash as allowed, in memory and in the file.
func (t *Trust) Allow(hash string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ok[hash] {
		return nil
	}
	t.ok[hash] = true
	if t.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o700); err != nil {
		return err
	}
	fh, err := os.OpenFile(t.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fh.WriteString(hash + "\n")
	return errors.Join(err, fh.Close())
}

// CommandHash keys a view's command: the project, the view and the argv as
// it would run, so any change to what runs asks again.
func CommandHash(project, view string, argv []string) string {
	b, _ := json.Marshal(append([]string{project, view}, argv...))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// LocalRunner runs a view's command on the machine running the TUI, in Dir
// (the current dir when empty), keeping at most MaxOutput of its output.
type LocalRunner struct{ Dir string }

func (l LocalRunner) Run(ctx context.Context, view string, argv []string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = l.Dir
	out, stderr := &capped{max: MaxOutput}, &capped{max: 4 << 10}
	cmd.Stdout, cmd.Stderr = out, stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("timed out after %s", timeout)
		}
		if s := strings.TrimSpace(firstLine(stderr.b.String())); s != "" {
			return nil, fmt.Errorf("%v: %s", err, s)
		}
		return nil, err
	}
	if out.over {
		return nil, fmt.Errorf("output is larger than %d MiB", MaxOutput>>20)
	}
	return out.b.Bytes(), nil
}

// capped keeps the first max bytes written to it.
type capped struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); len(p) > room {
		c.b.Write(p[:max(0, room)])
		c.over = true
		return len(p), nil
	}
	return c.b.Write(p)
}
