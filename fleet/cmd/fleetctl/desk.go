package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/claudehooks"
)

const deskUsage = `usage: fleetctl desk hooks --print | --install`

// deskCmd is `fleetctl desk`:
//
//	fleetctl desk hooks --print      the desk's hooks that keep Claude Code from waiting, as a settings fragment
//	fleetctl desk hooks --install    merge them into this machine's ~/.claude/settings.json
func deskCmd(args []string) error {
	if len(args) == 0 || args[0] != "hooks" {
		return errors.New(deskUsage)
	}
	var show, install bool
	_, pos, err := flags("desk hooks", args[1:], func(fs *flag.FlagSet) {
		fs.BoolVar(&show, "print", false, "print the hooks as a settings fragment")
		fs.BoolVar(&install, "install", false, "merge them into ~/.claude/settings.json, keeping a backup")
	})
	if err != nil {
		return err
	}
	if len(pos) > 0 || show == install {
		return errors.New(deskUsage)
	}
	if runtime.GOOS == "windows" {
		return errors.New("the hooks are POSIX shell: Linux and macOS only")
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(home, ".claude")
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if show {
		b, _, err := mergeHooks(nil, continuePath(dir))
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(b)
		return err
	}
	return installHooks(os.Stdout, dir, time.Now())
}

// continuePath is the StopFailure hook's script in a Claude Code config directory.
func continuePath(dir string) string { return filepath.Join(dir, "fleet", "desk-continue.sh") }

// installHooks merges the hooks into dir's settings.json and says on w what changed.
func installHooks(w io.Writer, dir string, now time.Time) error {
	file := filepath.Join(dir, "settings.json")
	if p, err := filepath.EvalSymlinks(file); err == nil {
		file = p // a dotfiles link stays one
	} else if _, lerr := os.Lstat(file); lerr == nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	mode := os.FileMode(0o600)
	old, err := os.ReadFile(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		fi, err := os.Stat(file)
		if err != nil {
			return err
		}
		mode = fi.Mode().Perm()
	}
	merged, added, err := mergeHooks(old, continuePath(dir))
	if err != nil {
		return fmt.Errorf("%s: %w; nothing was changed", file, err)
	}
	script := continuePath(dir)
	if b, err := os.ReadFile(script); err != nil || !bytes.Equal(b, claudehooks.Continue) {
		if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
			return err
		}
		if err := replaceFile(script, claudehooks.Continue, 0o700); err != nil {
			return err
		}
		fmt.Fprintf(w, "wrote %s\n", script)
	}
	if len(added) == 0 {
		fmt.Fprintf(w, "%s has the hooks already\n", file)
		return nil
	}
	if old != nil {
		backup := file + ".bak-" + now.Format("20060102-150405")
		f, err := os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = f.Write(old)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		fmt.Fprintf(w, "backup: %s\n", backup)
	}
	if b, err := os.ReadFile(file); (err != nil && !errors.Is(err, os.ErrNotExist)) || !bytes.Equal(b, old) {
		return fmt.Errorf("%s changed meanwhile; nothing was changed: run it again", file)
	}
	if err := replaceFile(file, merged, mode); err != nil {
		return err
	}
	fmt.Fprintf(w, "added to %s:\n", file)
	for _, a := range added {
		fmt.Fprintf(w, "+ %s\n", a)
	}
	fmt.Fprintln(w, "sessions started from now on have them")
	return nil
}

// replaceFile writes path whole, or not at all.
func replaceFile(path string, b []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(mode), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// mergeHooks is a settings.json (nil for none) with the hooks in it, everything else and its order kept, and a line
// for each change; the same bytes and no line when it has them already.
func mergeHooks(old []byte, script string) (merged []byte, added []string, err error) {
	top := object{}
	if len(bytes.TrimSpace(old)) > 0 {
		if top, err = parseObject(old); err != nil {
			return nil, nil, err
		}
	}

	perms, err := parseObject(top.get("permissions"))
	if err != nil {
		return nil, nil, fmt.Errorf("permissions: %w", err)
	}
	deny, err := parseArray(perms.get("deny"))
	if err != nil {
		return nil, nil, fmt.Errorf("permissions.deny: %w", err)
	}
	if !slices.ContainsFunc(deny, func(r json.RawMessage) bool { return asString(r) == "EnterPlanMode" }) {
		perms.set("deny", rawJSON(append(deny, rawJSON("EnterPlanMode"))))
		top.set("permissions", rawJSON(perms))
		added = append(added, `permissions.deny: "EnterPlanMode"`)
	}

	hooks, err := parseObject(top.get("hooks"))
	if err != nil {
		return nil, nil, fmt.Errorf("hooks: %w", err)
	}
	for _, h := range []struct {
		event, mark string // mark is in every version of the hook's command
		entry       claudehooks.Entry
	}{
		{"StopFailure", filepath.Base(script), claudehooks.StopFailure(script)},
		{"PermissionRequest", claudehooks.DenyMark, claudehooks.PermissionRequest()},
	} {
		entries, err := parseArray(hooks.get(h.event))
		if err != nil {
			return nil, nil, fmt.Errorf("hooks.%s: %w", h.event, err)
		}
		entries, has, err := withoutStale(entries, h.mark, h.entry.Hooks[0].Command)
		if err != nil {
			return nil, nil, fmt.Errorf("hooks.%s: %w", h.event, err)
		}
		if has {
			continue
		}
		hooks.set(h.event, rawJSON(append(entries, rawJSON(h.entry))))
		top.set("hooks", rawJSON(hooks))
		added = append(added, "hooks."+h.event+": "+string(rawJSON(h.entry)))
	}
	if len(added) == 0 {
		return old, nil, nil
	}
	var b bytes.Buffer
	if err := json.Indent(&b, rawJSON(top), "", "  "); err != nil {
		return nil, nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), added, nil
}

// withoutStale is an event's entries without an earlier version of our hook, or as they are when they hold command
// itself.
func withoutStale(entries []json.RawMessage, mark, command string) (kept []json.RawMessage, has bool, err error) {
	for _, e := range entries {
		entry, err := parseObject(e)
		if err != nil {
			return nil, false, err
		}
		hooks, err := parseArray(entry.get("hooks"))
		if err != nil {
			return nil, false, err
		}
		var others []json.RawMessage
		for _, h := range hooks {
			hook, err := parseObject(h)
			if err != nil {
				return nil, false, err
			}
			switch c := asString(hook.get("command")); {
			case c == command:
				return entries, true, nil
			case !strings.Contains(c, mark):
				others = append(others, h)
			}
		}
		if len(others) == len(hooks) {
			kept = append(kept, e)
		} else if len(others) > 0 {
			entry.set("hooks", rawJSON(others))
			kept = append(kept, rawJSON(entry))
		}
	}
	return kept, false, nil
}

// object is a JSON object with its keys in the order they were written.
type object []member

type member struct {
	key   string
	value json.RawMessage
}

func (o object) get(key string) json.RawMessage {
	for _, m := range o {
		if m.key == key {
			return m.value
		}
	}
	return nil
}

func (o *object) set(key string, v json.RawMessage) {
	for i := range *o {
		if (*o)[i].key == key {
			(*o)[i].value = v
			return
		}
	}
	*o = append(*o, member{key, v})
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(rawJSON(m.key))
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// parseObject reads one JSON object, empty for no value; a key written twice is refused, for which one counts is
// anyone's guess.
func parseObject(raw []byte) (object, error) {
	o := object{}
	if raw == nil {
		return o, nil
	}
	if err := json.Unmarshal(raw, new(any)); err != nil {
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if o.get(key) != nil {
			return nil, fmt.Errorf("%q is there twice", key)
		}
		o = append(o, member{key, v})
	}
	return o, nil
}

func parseArray(raw json.RawMessage) ([]json.RawMessage, error) {
	if raw == nil {
		return nil, nil
	}
	var a []json.RawMessage
	if err := json.Unmarshal(raw, &a); err != nil || a == nil {
		return nil, errors.New("not a JSON array")
	}
	return a, nil
}

func asString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// rawJSON is v as JSON, with no HTML escapes.
func rawJSON(v any) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSpace(b.Bytes())
}
