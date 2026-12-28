package fleetctl

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/internal/claudehooks"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

const deskUsage = `usage: fleetctl desk hooks --print | --install | --uninstall
       fleetctl desk writers [<OS user>] [--json]
       fleetctl desk clear-writers <OS user> [--yes]`

// deskCmd is `fleetctl desk`:
//
//	fleetctl desk hooks --print      the desk's hooks that keep Claude Code from waiting, as a settings fragment
//	fleetctl desk hooks --install    merge them into this machine's ~/.claude/settings.json
//	fleetctl desk hooks --uninstall  take out what --install added, and nothing else
//	fleetctl desk writers [U]        who wrote in the sessions of each OS user, for memory
//	fleetctl desk clear-writers U    nothing of earlier writers runs as OS user U: memory may count them no more
func deskCmd(args []string) error {
	if len(args) > 0 && args[0] == "clear-writers" {
		return clearWriters(args[1:])
	}
	if len(args) > 0 && args[0] == "writers" {
		return deskWriters(args[1:])
	}
	if len(args) == 0 || args[0] != "hooks" {
		return errors.New(deskUsage)
	}
	var show, install, uninstall bool
	_, pos, err := flags("desk hooks", args[1:], func(fs *flag.FlagSet) {
		fs.BoolVar(&show, "print", false, "print the hooks as a settings fragment")
		fs.BoolVar(&install, "install", false, "merge them into ~/.claude/settings.json, keeping a backup")
		fs.BoolVar(&uninstall, "uninstall", false, "take what --install added out of ~/.claude/settings.json, keeping a backup")
	})
	if err != nil {
		return err
	}
	asked := 0
	for _, f := range []bool{show, install, uninstall} {
		if f {
			asked++
		}
	}
	if len(pos) > 0 || asked != 1 {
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
		b, _, _, err := mergeHooks(nil, continuePath(dir))
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(b)
		return err
	}
	if uninstall {
		return uninstallHooks(os.Stdout, dir, time.Now())
	}
	return installHooks(os.Stdout, dir, time.Now())
}

// deskWriters prints who wrote in the sessions of each OS user, and changes nothing.
func deskWriters(args []string) error {
	var asJSON bool
	_, pos, err := flags("desk writers", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") })
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New(deskUsage)
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	all, err := writersOf(c, strings.Join(pos, ""))
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(all)
	}
	for _, w := range all {
		printWriters(os.Stdout, w)
	}
	return nil
}

func writersOf(c *client, user string) (all []fleetapi.DeskWriters, err error) {
	path := fleetapi.PathDeskWriters
	if user != "" {
		path += "?user=" + url.QueryEscape(user)
	}
	return all, c.do("GET", path, nil, &all)
}

// programsMost is how many programs of an OS user are printed.
const programsMost = 40

func printWriters(w io.Writer, u fleetapi.DeskWriters) {
	names := func(logins []string) string {
		if len(logins) == 0 {
			return "nobody"
		}
		out := make([]string, len(logins))
		for i, l := range logins {
			switch l {
			case "":
				l = "somebody at the host"
			case "?":
				l = "somebody without a login"
			}
			out[i] = printable(l)
		}
		return strings.Join(out, ", ")
	}
	fmt.Fprintf(w, "%s\n", printable(u.User))
	if u.Known {
		fmt.Fprintf(w, "  wrote there: %s\n", names(u.Writers))
	} else {
		fmt.Fprintf(w, "  wrote there: UNKNOWN, others than these may have: %s. Sessions there get no memory\n", names(u.Writers))
	}
	fmt.Fprintf(w, "  has or had a session there: %s\n", names(u.Owners))
	for _, c := range u.Cleared {
		fmt.Fprintf(w, "  cleared by %s, %s\n", printable(c.By), c.At.Local().Format("2006-01-02 15:04"))
	}
	if len(u.Sessions) > 0 {
		fmt.Fprintf(w, "  sessions now: %s\n", printable(strings.Join(u.Sessions, ", ")))
	}
	for i, p := range u.Programs {
		if i == programsMost {
			fmt.Fprintf(w, "  … and %d more programs\n", len(u.Programs)-i)
			break
		}
		fmt.Fprintf(w, "  runs now: %s\n", printable(p))
	}
	if u.Unseen != "" {
		fmt.Fprintf(w, "  its programs cannot be seen: %s\n", printable(u.Unseen))
	}
}

// clearWriters has fleetd forget who had a session or wrote in one as an OS
// user, once whoever asks has seen what is there and said so.
func clearWriters(args []string) error {
	var yes bool
	_, pos, err := flags("desk clear-writers", args, func(fs *flag.FlagSet) { fs.BoolVar(&yes, "yes", false, "") })
	if err != nil {
		return err
	}
	if len(pos) != 1 || pos[0] == "" {
		return errors.New(deskUsage)
	}
	if name := sessionName(); name != "operator" || os.Getenv("FLEET_DESK_SESSION") != "" {
		return errors.New("an admin clears this, and no agent or session: run it yourself, in a terminal outside of them")
	}
	if !yes && !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("it asks at a terminal: run it in one, or give --yes")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	all, err := writersOf(c, pos[0])
	if err != nil {
		return err
	}
	if len(all) != 1 {
		return fmt.Errorf("fleetd knows nothing of OS user %s", pos[0])
	}
	if err := confirmClear(all[0], yes, os.Stdin, os.Stdout); err != nil {
		return err
	}
	if err := c.do("POST", fleetapi.PathDeskWriters, fleetapi.DeskClearWriters{User: pos[0]}, nil); err != nil {
		return err
	}
	fmt.Printf("cleared: who wrote as %s until now counts no more\n", pos[0])
	return nil
}

func confirmClear(u fleetapi.DeskWriters, yes bool, in io.Reader, out io.Writer) error {
	printWriters(out, u)
	fmt.Fprintf(out, `
Clearing means: whoever wrote as %[1]s before is taken as gone, with everything they started. A person's own
memory can then be told in sessions of %[1]s. If a program of somebody else still runs there, it can read that.
fleetd sees only the sessions and programs above. Look yourself at what starts later: its crontab, its services,
its shell's files. A session above that somebody else wrote in is best ended first.
`, printable(u.User))
	if yes {
		return nil
	}
	fmt.Fprint(out, "Type the OS user's name to clear it: ")
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(line) != u.User {
		return fmt.Errorf("not cleared: the name typed was not %s", u.User)
	}
	return nil
}

// continuePath is the StopFailure hook's script in a Claude Code config directory.
func continuePath(dir string) string { return filepath.Join(dir, "fleet", "desk-continue.sh") }

// recordPath is where --install notes what of the settings is its own beside its hooks, for --uninstall.
func recordPath(dir string) string { return filepath.Join(dir, "fleet", "desk-hooks.json") }

// record is what --install added: the EnterPlanMode rule, and the objects and lists it had to make, by dotted path.
type record struct {
	PlanRule bool     `json:"plan_rule"`
	Made     []string `json:"made"`
}

// readSettings is dir's settings.json, past a link: nil for none.
func readSettings(dir string) (file string, old []byte, mode os.FileMode, err error) {
	file, mode = filepath.Join(dir, "settings.json"), 0o600
	if p, err := filepath.EvalSymlinks(file); err == nil {
		file = p // a dotfiles link stays one
	} else if _, lerr := os.Lstat(file); lerr == nil {
		return "", nil, 0, fmt.Errorf("%s: %w", file, err)
	}
	old, err = os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return file, nil, mode, nil
	}
	if err != nil {
		return "", nil, 0, err
	}
	fi, err := os.Stat(file)
	if err != nil {
		return "", nil, 0, err
	}
	return file, old, fi.Mode().Perm(), nil
}

// writeSettings puts merged in place of old, which it keeps as a backup.
func writeSettings(w io.Writer, file string, old, merged []byte, mode os.FileMode, now time.Time) error {
	if old != nil {
		first := file + ".bak-" + now.Format("20060102-150405")
		backup := first
		f, err := os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		for n := 2; errors.Is(err, os.ErrExist) && n < 100; n++ {
			backup = fmt.Sprintf("%s-%d", first, n)
			f, err = os.OpenFile(backup, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		}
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
	return replaceFile(file, merged, mode)
}

// installHooks merges the hooks into dir's settings.json and says on w what changed.
func installHooks(w io.Writer, dir string, now time.Time) error {
	file, old, mode, err := readSettings(dir)
	if err != nil {
		return err
	}
	merged, added, rec, err := mergeHooks(old, continuePath(dir))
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
	if err := writeSettings(w, file, old, merged, mode, now); err != nil {
		return err
	}
	fmt.Fprintf(w, "added to %s:\n", file)
	for _, a := range added {
		fmt.Fprintf(w, "+ %s\n", a)
	}
	was, _ := readRecord(dir)
	rec.PlanRule = rec.PlanRule || was.PlanRule
	rec.Made = append(was.Made, rec.Made...)
	if err := replaceFile(recordPath(dir), rawJSON(rec), 0o600); err != nil {
		return fmt.Errorf("the hooks are in, but --uninstall will leave the EnterPlanMode rule: %w", err)
	}
	fmt.Fprintln(w, "running sessions pick them up within seconds, new ones start with them")
	return nil
}

// readRecord is what --install noted in dir, and whether it did.
func readRecord(dir string) (rec record, ok bool) {
	b, err := os.ReadFile(recordPath(dir))
	return rec, err == nil && json.Unmarshal(b, &rec) == nil
}

// uninstallHooks takes out of dir's settings.json what installHooks added, and says on w what changed.
func uninstallHooks(w io.Writer, dir string, now time.Time) error {
	file, old, mode, err := readSettings(dir)
	if err != nil {
		return err
	}
	rec, noted := readRecord(dir)
	left, removed, err := unmergeHooks(old, continuePath(dir), rec)
	if err != nil {
		return fmt.Errorf("%s: %w; nothing was changed", file, err)
	}
	if len(removed) == 0 {
		fmt.Fprintf(w, "%s has none of the hooks\n", file)
	} else {
		if err := writeSettings(w, file, old, left, mode, now); err != nil {
			return err
		}
		fmt.Fprintf(w, "removed from %s:\n", file)
		for _, r := range removed {
			fmt.Fprintf(w, "- %s\n", r)
		}
		if !noted {
			fmt.Fprintln(w, "a permissions.deny rule EnterPlanMode, if there, was left: nothing says --install added it")
		}
		fmt.Fprintln(w, "running sessions drop them within seconds")
	}
	if _, err := os.Stat(continuePath(dir)); err == nil {
		fmt.Fprintf(w, "%s was left: a lead's session may run it\n", continuePath(dir))
	}
	if err := os.Remove(recordPath(dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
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

// ourHook is one hook of ours: its event, and marks of which one is in every version of its command.
type ourHook struct {
	event string
	marks []string
	entry claudehooks.Entry
}

func ourHooks(script string) []ourHook {
	return []ourHook{
		{"StopFailure", []string{filepath.Base(script)}, claudehooks.StopFailure(script)},
		{"PermissionRequest", claudehooks.DenyMarks, claudehooks.PermissionRequest()},
	}
}

// settings is a settings.json taken apart where the hooks go.
type settings struct {
	top, perms, hooks object
	deny              []json.RawMessage
}

func parseSettings(old []byte) (s settings, err error) {
	if len(bytes.TrimSpace(old)) > 0 {
		if s.top, err = parseObject(old); err != nil {
			return s, err
		}
	}
	if s.perms, err = parseObject(s.top.get("permissions")); err != nil {
		return s, fmt.Errorf("permissions: %w", err)
	}
	if s.deny, err = parseArray(s.perms.get("deny")); err != nil {
		return s, fmt.Errorf("permissions.deny: %w", err)
	}
	if s.hooks, err = parseObject(s.top.get("hooks")); err != nil {
		return s, fmt.Errorf("hooks: %w", err)
	}
	return s, nil
}

func isPlanRule(r json.RawMessage) bool { return asString(r) == "EnterPlanMode" }

// mergeHooks is a settings.json (nil for none) with the hooks in it, everything else and its order kept, a line for
// each change, and the record of them; the same bytes and no line when it has them already.
func mergeHooks(old []byte, script string) (merged []byte, added []string, rec record, err error) {
	s, err := parseSettings(old)
	if err != nil {
		return nil, nil, rec, err
	}
	made := func(o object, key, path string) {
		if o.get(key) == nil {
			rec.Made = append(rec.Made, path)
		}
	}
	if !slices.ContainsFunc(s.deny, isPlanRule) {
		made(s.top, "permissions", "permissions")
		made(s.perms, "deny", "permissions.deny")
		s.perms.set("deny", rawJSON(append(s.deny, rawJSON("EnterPlanMode"))))
		s.top.set("permissions", rawJSON(s.perms))
		added = append(added, `permissions.deny: "EnterPlanMode"`)
		rec.PlanRule = true
	}
	for _, h := range ourHooks(script) {
		entries, err := parseArray(s.hooks.get(h.event))
		if err != nil {
			return nil, nil, rec, fmt.Errorf("hooks.%s: %w", h.event, err)
		}
		others, ours, err := withoutOurs(entries, h.marks)
		if err != nil {
			return nil, nil, rec, fmt.Errorf("hooks.%s: %w", h.event, err)
		}
		if slices.Contains(ours, h.entry.Hooks[0].Command) {
			continue
		}
		made(s.top, "hooks", "hooks")
		made(s.hooks, h.event, "hooks."+h.event)
		s.hooks.set(h.event, rawJSON(append(others, rawJSON(h.entry))))
		s.top.set("hooks", rawJSON(s.hooks))
		added = append(added, "hooks."+h.event+": "+string(rawJSON(h.entry)))
	}
	if len(added) == 0 {
		return old, nil, rec, nil
	}
	merged, err = indented(s.top)
	return merged, added, rec, err
}

// unmergeHooks is a settings.json without the hooks, and without the rule and the emptied objects and lists that rec
// says are ours, and a line for each change.
func unmergeHooks(old []byte, script string, rec record) (left []byte, removed []string, err error) {
	s, err := parseSettings(old)
	if err != nil {
		return nil, nil, err
	}
	// put sets key to v, or takes it out when v is empty and ours.
	put := func(o *object, key, path string, v json.RawMessage, n int) {
		if n == 0 && slices.Contains(rec.Made, path) {
			*o = slices.DeleteFunc(*o, func(m member) bool { return m.key == key })
			return
		}
		o.set(key, v)
	}
	if i := slices.IndexFunc(s.deny, isPlanRule); i >= 0 && rec.PlanRule {
		s.deny = slices.Delete(s.deny, i, i+1)
		put(&s.perms, "deny", "permissions.deny", rawJSON(s.deny), len(s.deny))
		put(&s.top, "permissions", "permissions", rawJSON(s.perms), len(s.perms))
		removed = append(removed, `permissions.deny: "EnterPlanMode"`)
	}
	for _, h := range ourHooks(script) {
		entries, err := parseArray(s.hooks.get(h.event))
		if err != nil {
			return nil, nil, fmt.Errorf("hooks.%s: %w", h.event, err)
		}
		others, ours, err := withoutOurs(entries, h.marks)
		if err != nil {
			return nil, nil, fmt.Errorf("hooks.%s: %w", h.event, err)
		}
		if len(ours) == 0 {
			continue
		}
		put(&s.hooks, h.event, "hooks."+h.event, rawJSON(others), len(others))
		put(&s.top, "hooks", "hooks", rawJSON(s.hooks), len(s.hooks))
		for _, c := range ours {
			removed = append(removed, "hooks."+h.event+": "+c)
		}
	}
	if len(removed) == 0 {
		return old, nil, nil
	}
	left, err = indented(s.top)
	return left, removed, err
}

func indented(o object) ([]byte, error) {
	var b bytes.Buffer
	if err := json.Indent(&b, rawJSON(o), "", "  "); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// withoutOurs is an event's entries without any version of our hook, and the commands of those taken out.
func withoutOurs(entries []json.RawMessage, marks []string) (kept []json.RawMessage, ours []string, err error) {
	kept = []json.RawMessage{}
	for _, e := range entries {
		entry, err := parseObject(e)
		if err != nil {
			return nil, nil, err
		}
		hooks, err := parseArray(entry.get("hooks"))
		if err != nil {
			return nil, nil, err
		}
		var others []json.RawMessage
		for _, h := range hooks {
			hook, err := parseObject(h)
			if err != nil {
				return nil, nil, err
			}
			c := asString(hook.get("command"))
			if slices.ContainsFunc(marks, func(m string) bool { return strings.Contains(c, m) }) {
				ours = append(ours, c)
			} else {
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
	return kept, ours, nil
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
