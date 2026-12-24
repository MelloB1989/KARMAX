package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// karmax work hooks: puts `karmax work hook` in a Claude Code settings file,
// takes it out again, or shows what would change.
//
// The file is the operator's, and other programs keep things in it. So it is
// edited as text at the places a JSON scanner finds, and nothing else moves.

func workHooksCmd() *cobra.Command {
	var file, binary string
	cmd := &cobra.Command{Use: "hooks", Short: "Give your own Claude Code sessions KARMAX's memory",
		Long: "Edits the Claude Code settings file named by --settings so that each session starts with its company's memory\n" +
			"and hears what changes. Nothing is edited until you run install, and remove puts the file back."}
	cmd.PersistentFlags().StringVar(&file, "settings", "", "the settings file to edit; there is no default")
	var yes bool
	cmd.PersistentFlags().StringVar(&binary, "binary", "", "the karmax the hooks run (default: this one)")
	_ = cmd.MarkPersistentFlagRequired("settings")

	open := func() (*settingsFile, string, error) {
		if binary == "" {
			var err error
			if binary, err = os.Executable(); err != nil {
				return nil, "", err
			}
		}
		f, err := openSettings(file)
		return f, binary, err
	}
	cmd.AddCommand(
		&cobra.Command{Use: "show", Short: "Print what install would change, and change nothing", Args: cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				f, bin, err := open()
				if err != nil {
					return err
				}
				next, err := addHooks(f.text, bin)
				if err != nil {
					return fmt.Errorf("%s: %w", file, err)
				}
				if next == f.text {
					fmt.Fprintf(c.OutOrStdout(), "The hooks are already in %s.\n", file)
					return nil
				}
				fmt.Fprintf(c.OutOrStdout(), "install would change %s:\n%s", file, changedLines(f.text, next))
				return nil
			}},
		&cobra.Command{Use: "install", Short: "Add the hooks, keeping a dated copy of the file", Args: cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				f, bin, err := open()
				if err != nil {
					return err
				}
				next, err := addHooks(f.text, bin)
				if err != nil {
					return fmt.Errorf("%s: %w", file, err)
				}
				if next == f.text {
					fmt.Fprintf(c.OutOrStdout(), "The hooks are already in %s.\n", file)
					return nil
				}
				fmt.Fprintf(c.OutOrStdout(), "This changes %s:\n%s", file, changedLines(f.text, next))
				if !yes {
					fmt.Fprint(c.OutOrStdout(), "Add the hooks? Type yes: ")
					said, _ := bufio.NewReader(c.InOrStdin()).ReadString('\n')
					if strings.TrimSpace(strings.ToLower(said)) != "yes" {
						fmt.Fprintln(c.OutOrStdout(), "\nNothing was changed.")
						return nil
					}
				}
				kept, err := f.backup()
				if err != nil {
					return err
				}
				if err := f.write(next); err != nil {
					return err
				}
				fmt.Fprintf(c.OutOrStdout(), "Added the hooks to %s.\n", file)
				if kept != "" {
					fmt.Fprintf(c.OutOrStdout(), "The file as it was: %s\n", kept)
				}
				return nil
			}},
		&cobra.Command{Use: "remove", Short: "Take the hooks out and put the file back as it was", Args: cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				f, bin, err := open()
				if err != nil {
					return err
				}
				next, err := dropHooks(f.text)
				if err != nil {
					return fmt.Errorf("%s: %w", file, err)
				}
				if next == f.text {
					fmt.Fprintf(c.OutOrStdout(), "The hooks are not installed in %s.\n", file)
					return nil
				}
				if was, ok := f.before(next, bin); ok {
					next = was
				} else if fresh, err := addHooks("", bin); err == nil && fresh == f.text {
					// install made the file, and nothing was added since.
					if err := os.Remove(f.path); err != nil {
						return err
					}
					fmt.Fprintf(c.OutOrStdout(), "Removed %s, which held only the hooks.\n", file)
					return nil
				}
				if err := f.write(next); err != nil {
					return err
				}
				fmt.Fprintf(c.OutOrStdout(), "Took the hooks out of %s.\n", file)
				return nil
			}},
	)
	install, _, _ := cmd.Find([]string{"install"})
	install.Flags().BoolVar(&yes, "yes", false, "do not ask")
	return cmd
}

// ── the file ────────────────────────────────────────────────────────────────

type settingsFile struct {
	path   string // behind any link
	text   string
	mode   fs.FileMode
	exists bool
}

func openSettings(path string) (*settingsFile, error) {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	f := &settingsFile{path: path, mode: 0o600}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	} else if err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, fmt.Errorf("%s is empty, which is not JSON", path)
	}
	f.text, f.mode, f.exists = string(b), st.Mode().Perm(), true
	return f, nil
}

const backupMark = ".karmax-"

// backup keeps the file as it is and returns the copy's name.
func (f *settingsFile) backup() (string, error) {
	if !f.exists {
		return "", nil
	}
	base := f.path + backupMark + time.Now().Format("2006-01-02-150405")
	for i := 0; i < 100; i++ {
		name := base
		if i > 0 {
			name += fmt.Sprintf(".%d", i)
		}
		out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode)
		if errors.Is(err, fs.ErrExist) {
			continue
		} else if err != nil {
			return "", err
		}
		_, err = out.WriteString(f.text)
		if e := out.Close(); err == nil {
			err = e
		}
		return name, err
	}
	return "", fmt.Errorf("%s: too many copies of this second", base)
}

// before is the copy install kept, if nothing but the hooks has changed since:
// without, the file without its hooks.
func (f *settingsFile) before(without, bin string) (string, bool) {
	entries, _ := os.ReadDir(filepath.Dir(f.path))
	for _, e := range slices.Backward(entries) {
		if !strings.HasPrefix(e.Name(), filepath.Base(f.path)+backupMark) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(f.path), e.Name()))
		if err != nil {
			continue
		}
		was := string(b)
		if bare, err := dropHooks(was); err != nil || bare != was {
			continue // taken while the hooks were in
		}
		with, err := addHooks(was, bin)
		if err != nil {
			continue
		}
		if again, err := dropHooks(with); err == nil && again == without {
			return was, true
		}
	}
	return "", false
}

// write replaces the file in one step, unless somebody else just did.
func (f *settingsFile) write(text string) error {
	now, err := os.ReadFile(f.path)
	if err != nil && !(errors.Is(err, fs.ErrNotExist) && !f.exists) {
		return err
	}
	if string(now) != f.text {
		return fmt.Errorf("%s changed in the meantime: run it again", f.path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), filepath.Base(f.path)+".new-*")
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(text)
	if e := tmp.Chmod(f.mode); err == nil {
		err = e
	}
	if e := tmp.Sync(); err == nil {
		err = e
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), f.path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// ── the hooks ───────────────────────────────────────────────────────────────

// hookEvents are the hooks in the order they are added.
var hookEvents = []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "Stop", "SessionEnd"}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type hookEntry struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

func ourHook(event, bin string) hookEntry {
	// The shell must not report a karmax that is gone or older, either.
	e := hookEntry{Hooks: []hookCommand{{Type: "command",
		Command: "'" + strings.ReplaceAll(bin, "'", `'\''`) + "' work hook " + event + " 2>/dev/null || :",
		Timeout: int(hookLimits[event]/time.Second) + 1}}}
	if event == "PostToolUse" {
		e.Matcher = "Bash"
	}
	return e
}

var reOurHook = regexp.MustCompile(` work hook (?:SessionStart|UserPromptSubmit|PostToolUse|Stop|SessionEnd)(?:\s|$)`)

// ours are the entries of a hook's list that hold a hook of KARMAX's, and
// where in each.
func ours(text string, list *node) (out [][2]int) {
	if list == nil || list.kind != '[' {
		return nil
	}
	for i, entry := range list.items {
		hooks := entry.get("hooks")
		if hooks == nil || hooks.kind != '[' {
			continue
		}
		for j, h := range hooks.items {
			c := h.get("command")
			var s string
			if c != nil && c.kind == '"' && json.Unmarshal([]byte(text[c.from:c.to]), &s) == nil && reOurHook.MatchString(s) {
				out = append(out, [2]int{i, j})
			}
		}
	}
	return out
}

// addHooks is text with every hook of KARMAX's in it once, as bin runs it.
func addHooks(text, bin string) (string, error) {
	if text == "" {
		text = "{\n}\n"
	}
	for _, event := range hookEvents {
		root, err := scanSettings(text)
		if err != nil {
			return "", err
		}
		want := ourHook(event, bin)
		hooks := root.get("hooks")
		if hooks == nil {
			text = insert(text, root, root, "hooks", map[string]any{event: []any{want}})
			continue
		}
		list := hooks.get(event)
		if list == nil {
			text = insert(text, root, hooks, event, []any{want})
			continue
		}
		have := ours(text, list)
		if len(have) == 0 {
			text = insert(text, root, list, "", want)
			continue
		}
		h := list.items[have[0][0]].get("hooks").items[have[0][1]]
		var is hookCommand
		if json.Unmarshal([]byte(text[h.from:h.to]), &is) != nil || is != want.Hooks[0] {
			text = text[:h.from] + layout(want.Hooks[0], lineIndent(text, h.from), unitOf(text, root), strings.Contains(text[h.from:h.to], "\n"), text) + text[h.to:]
		}
	}
	return text, nil
}

// dropHooks is text without any hook of KARMAX's, and without the lists and
// objects that held nothing else.
func dropHooks(text string) (string, error) {
	if text == "" {
		return text, nil
	}
	for {
		root, err := scanSettings(text)
		if err != nil {
			return "", err
		}
		hooks := root.get("hooks")
		var from, to int
		for _, event := range hookEvents {
			list := hooks.get(event)
			have := ours(text, list)
			if len(have) == 0 {
				continue
			}
			i, j := have[0][0], have[0][1]
			in := list.items[i].get("hooks")
			switch {
			case len(in.items) > 1:
				from, to = in.span(j)
			case len(list.items) > 1:
				from, to = list.span(i)
			case len(hooks.items) > 1:
				from, to = hooks.span(hooks.index(event))
			default:
				from, to = root.span(root.index("hooks"))
			}
			break
		}
		if to == 0 {
			return text, nil
		}
		text = text[:from] + text[to:]
	}
}

// ── JSON as text ────────────────────────────────────────────────────────────

// node is a value and where it is in the text.
type node struct {
	kind     byte // its first character
	from, to int
	keys     []string // of an object, with each key's place in keyAt
	keyAt    []int
	items    []*node
}

func (n *node) index(key string) int {
	if n == nil || n.kind != '{' {
		return -1
	}
	for i := len(n.keys) - 1; i >= 0; i-- { // of two, the last one counts
		if n.keys[i] == key {
			return i
		}
	}
	return -1
}

func (n *node) get(key string) *node {
	if i := n.index(key); i >= 0 {
		return n.items[i]
	}
	return nil
}

func (n *node) start(i int) int {
	if n.kind == '{' {
		return n.keyAt[i]
	}
	return n.items[i].from
}

// span is what goes when member i does, its comma included.
func (n *node) span(i int) (from, to int) {
	switch {
	case i > 0:
		return n.items[i-1].to, n.items[i].to
	case len(n.items) > 1:
		return n.start(0), n.start(1)
	}
	return n.from + 1, n.to - 1
}

// scanSettings finds every value of a settings file, and refuses one that is
// not an object, or whose hooks are not what Claude Code takes.
func scanSettings(text string) (*node, error) {
	if !json.Valid([]byte(text)) {
		var v any
		return nil, fmt.Errorf("not JSON, so it is left alone: %w", json.Unmarshal([]byte(text), &v))
	}
	at := 0
	root := scanValue(text, &at)
	if root.kind != '{' {
		return nil, errors.New("not a settings object, so it is left alone")
	}
	if hooks := root.get("hooks"); hooks != nil {
		if hooks.kind != '{' {
			return nil, errors.New(`"hooks" is not an object, so it is left alone`)
		}
		for _, e := range hookEvents {
			if l := hooks.get(e); l != nil && l.kind != '[' {
				return nil, fmt.Errorf(`"hooks.%s" is not a list, so it is left alone`, e)
			}
		}
	}
	return root, nil
}

// scanValue reads the value at *at. The text is known to be valid JSON.
func scanValue(s string, at *int) *node {
	space := func() {
		for *at < len(s) && strings.IndexByte(" \t\r\n", s[*at]) >= 0 {
			*at++
		}
	}
	space()
	n := &node{kind: s[*at], from: *at}
	switch n.kind {
	case '"':
		for *at++; s[*at] != '"'; *at++ {
			if s[*at] == '\\' {
				*at++
			}
		}
		*at++
	case '{', '[':
		for *at++; ; {
			if space(); s[*at] == ',' {
				*at++
				space()
			}
			if s[*at] == '}' || s[*at] == ']' {
				*at++
				break
			}
			if n.kind == '{' {
				k := scanValue(s, at)
				var name string
				_ = json.Unmarshal([]byte(s[k.from:k.to]), &name)
				n.keys, n.keyAt = append(n.keys, name), append(n.keyAt, k.from)
				space()
				*at++ // the colon
			}
			n.items = append(n.items, scanValue(s, at))
		}
	default:
		for *at < len(s) && strings.IndexByte(",]} \t\r\n", s[*at]) < 0 {
			*at++
		}
	}
	n.to = *at
	return n
}

// lineIndent is the white space the line of position at begins with.
func lineIndent(text string, at int) string {
	line := text[strings.LastIndexByte(text[:at], '\n')+1:]
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

// unitOf is one step of the file's own indentation.
func unitOf(text string, root *node) string {
	if len(root.items) > 0 {
		if at := root.start(0); strings.Contains(text[:at], "\n") {
			if in := lineIndent(text, at); in != "" {
				return in
			}
		}
	}
	return "  "
}

// layout is v as JSON, over several lines where its surroundings are.
func layout(v any, indent, unit string, lines bool, like string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if lines {
		e.SetIndent(indent, unit)
	}
	_ = e.Encode(v)
	out := strings.TrimSuffix(b.String(), "\n")
	if strings.Contains(like, "\r\n") {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out
}

// insert adds a last member to an object or a list, laid out as the ones that
// are there.
func insert(text string, root, into *node, key string, v any) string {
	unit := unitOf(text, root)
	lines := strings.Contains(text[root.from:root.to], "\n")
	indent := lineIndent(text, into.from) + unit
	at, comma, tail := into.from+1, "", ""
	if n := len(into.items); n > 0 {
		at, comma = into.items[n-1].to, ","
		first := into.start(0)
		if lines = strings.Contains(text[into.from:first], "\n"); lines {
			indent = lineIndent(text, first)
		}
	}
	nl := "\n"
	if strings.Contains(text, "\r\n") {
		nl = "\r\n"
	}
	member := ""
	if key != "" {
		member = `"` + key + `":`
		if lines {
			member += " "
		}
	}
	member += layout(v, indent, unit, lines, text)
	rest := text[at:]
	if len(into.items) == 0 {
		rest = text[into.to-1:]
		if lines {
			tail = nl + strings.TrimSuffix(indent, unit)
		}
	}
	if lines {
		member = nl + indent + member
	}
	return text[:at] + comma + member + tail + rest
}

// changedLines are the lines that differ, between those that do not.
func changedLines(was, now string) string {
	a, b := strings.Split(was, "\n"), strings.Split(now, "\n")
	// The longest run of lines both have, in order.
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var out strings.Builder
	skipped := false
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			if !skipped {
				out.WriteString("  ...\n")
			}
			skipped = true
			i, j = i+1, j+1
			continue
		case i < len(a) && (j == len(b) || common[i+1][j] >= common[i][j+1]):
			out.WriteString("- " + a[i] + "\n")
			i++
		default:
			out.WriteString("+ " + b[j] + "\n")
			j++
		}
		skipped = false
	}
	return out.String()
}
