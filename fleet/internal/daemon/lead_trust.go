package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
)

const (
	trustTimeout = 15 * time.Second
	trustTries   = 5
	// trustChanged is trustWriteScript's exit code when the file changed since it was read.
	trustChanged = 75
)

// trustFile names Claude Code's own state file, past a symlink: $1, or the running user's ~/.claude.json.
const trustFile = `f=${1:-$HOME/.claude.json}; f=$(readlink -f "$f" || echo "$f")
sum() { if [ -e "$f" ]; then cksum < "$f"; else echo none; fi; }
`

// trustReadScript prints the file's checksum on a line, then the file.
const trustReadScript = trustFile + `sum && if [ -e "$f" ]; then cat "$f"; fi`

// trustWriteScript replaces the file with stdin if its checksum is still $2, under the lock Claude Code itself takes
// (a directory, stale once a minute old); cp -p keeps the file's mode.
const trustWriteScript = trustFile + `umask 077
l="$f.lock"; n=0
until mkdir "$l" 2>/dev/null; do
	n=$((n+1)); [ $n -le 50 ] || { echo "$l is held" >&2; exit 1; }
	[ -z "$(find "$l" -maxdepth 0 -mmin +1 2>/dev/null)" ] || rmdir "$l"
	sleep 0.1
done
trap 'rmdir "$l"' EXIT
[ "$(sum)" = "$2" ] || exit 75
t="$f.fleetd.new"
if [ -e "$f" ]; then cp -p "$f" "$t" || exit 1; fi
cat > "$t" && mv -f "$t" "$f"`

// trustLeadDir marks dir, and only dir, as trusted in the ~/.claude.json of the user the lead runs as, so Claude Code
// does not stop at its trust dialog. A desk that is no *desk.Manager runs no Claude Code to ask.
func (f *Fleet) trustLeadDir(ctx context.Context, d LeadDesk, dir string) error {
	m, ok := d.(*desk.Manager)
	if !ok || m.ClaudeDir == "" {
		return nil
	}
	// Claude Code looks a folder up by its real path.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	argv, file := []string{"/bin/sh", "-c"}, m.ClaudeDir+".json"
	if u := f.cfg.Leads.User; u != "" {
		argv, file = append([]string{cmp.Or(m.Sudo, "sudo"), "-n", "-u", u, "-H", "--"}, argv...), ""
	}
	return trustDir(ctx, argv, file, dir)
}

// trustDir records dir as trusted in file through the shell argv; an empty file is that shell's user's own.
func trustDir(ctx context.Context, argv []string, file, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, trustTimeout)
	defer cancel()
	for range trustTries {
		out, err := trustRun(ctx, argv, nil, trustReadScript, file)
		if err != nil {
			return fmt.Errorf("reading .claude.json: %w", err)
		}
		sum, old, _ := bytes.Cut(out, []byte("\n"))
		body, err := withTrust(old, dir)
		if err != nil || body == nil {
			return err
		}
		_, err = trustRun(ctx, argv, bytes.NewReader(body), trustWriteScript, file, string(sum))
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == trustChanged {
			continue
		}
		if err != nil {
			return fmt.Errorf("writing .claude.json: %w", err)
		}
		return nil
	}
	return errors.New(".claude.json kept changing while fleetd wrote to it")
}

func trustRun(ctx context.Context, argv []string, stdin io.Reader, script string, args ...string) ([]byte, error) {
	argv = append(append(append([]string{}, argv...), script, "sh"), args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdin = "/", stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w (%s)", err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// withTrust is a .claude.json with dir trusted and everything else as it was; nil when dir already is.
func withTrust(old []byte, dir string) ([]byte, error) {
	type object = map[string]json.RawMessage
	top, projects, entry := object{}, object{}, object{}
	if len(bytes.TrimSpace(old)) > 0 {
		if err := json.Unmarshal(old, &top); err != nil {
			return nil, errors.New(".claude.json is not a JSON object; left as it is")
		}
	}
	if raw, ok := top["projects"]; ok {
		if err := json.Unmarshal(raw, &projects); err != nil {
			return nil, errors.New(".claude.json: projects is not an object; left as it is")
		}
	}
	if raw, ok := projects[dir]; ok {
		if err := json.Unmarshal(raw, &entry); err != nil {
			return nil, errors.New(".claude.json: the lead's project is not an object; left as it is")
		}
	}
	if string(entry["hasTrustDialogAccepted"]) == "true" {
		return nil, nil
	}
	// A JSON null unmarshals to a nil map.
	if top == nil {
		top = object{}
	}
	if projects == nil {
		projects = object{}
	}
	if entry == nil {
		entry = object{}
	}
	entry["hasTrustDialogAccepted"] = json.RawMessage("true")
	var err error
	if projects[dir], err = rawJSON(entry); err != nil {
		return nil, err
	}
	if top["projects"], err = rawJSON(projects); err != nil {
		return nil, err
	}
	return rawJSON(top)
}

// rawJSON is v indented as Claude Code writes it, with no HTML escapes.
func rawJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return b.Bytes(), err
}
