package views

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Templates are plain substitution: {{project.<name>}} from the caller's
// project values and {{vars.<name>}} from the spec's vars, nothing else.
// {{"{{"}} is a literal {{, for commands that take Go templates themselves.
// In the script argument of sh -c (or bash, zsh, …) each substituted value
// is single-quoted, so a value is never read as shell syntax.

const literalOpen = `"{{"`

// eachRef calls f on every {{ref}} in s, trimmed, and fails on an unclosed one.
func eachRef(s string, f func(ref string) (string, error)) (string, error) {
	var b strings.Builder
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			b.WriteString(s)
			return b.String(), nil
		}
		b.WriteString(s[:i])
		if strings.HasPrefix(s[i+2:], literalOpen+"}}") {
			b.WriteString("{{")
			s = s[i+4+len(literalOpen):]
			continue
		}
		j := strings.Index(s[i:], "}}")
		if j < 0 {
			return "", fmt.Errorf("unclosed {{ in %q", s)
		}
		v, err := f(strings.TrimSpace(s[i+2 : i+j]))
		if err != nil {
			return "", err
		}
		b.WriteString(v)
		s = s[i+j+2:]
	}
}

// checkTemplate checks that s refers only to project.* and to declared vars;
// a var's own value (inVar) may refer only to project.*.
func checkTemplate(s string, vars map[string]string, inVar bool) error {
	_, err := eachRef(s, func(ref string) (string, error) {
		ns, name, ok := strings.Cut(ref, ".")
		if !ok || !identName.MatchString(name) {
			return "", fmt.Errorf("{{%s}}: a template is {{project.<name>}} or {{vars.<name>}}", ref)
		}
		switch ns {
		case "project":
			return "", nil
		case "vars":
			if inVar {
				return "", fmt.Errorf("{{%s}}: vars may refer only to project values", ref)
			}
			if _, ok := vars[name]; !ok {
				return "", fmt.Errorf("{{%s}}: no var %q", ref, name)
			}
			return "", nil
		}
		return "", fmt.Errorf("{{%s}}: a template is {{project.<name>}} or {{vars.<name>}}", ref)
	})
	return err
}

// Expand fills s's templates from project and the spec's vars.
func (s *Spec) Expand(tmpl string, project map[string]string) (string, error) {
	return expand(tmpl, project, s.Vars, true, nil)
}

// ExpandArgv is the spec's command with its templates filled, values
// shell-quoted in an sh -c script.
func (s *Spec) ExpandArgv(project map[string]string) ([]string, error) {
	argv := make([]string, len(s.Source.Command))
	for i, a := range s.Source.Command {
		var q func(string) string
		if shellScript(s.Source.Command, i) {
			q = shellQuote
		}
		v, err := expand(a, project, s.Vars, true, q)
		if err != nil {
			return nil, fmt.Errorf("source.command[%d]: %v", i, err)
		}
		argv[i] = v
	}
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" || strings.ContainsRune(argv[0], 0) {
		return nil, errors.New("source.command[0]: the program is empty after expansion")
	}
	return argv, nil
}

var shells = []string{"sh", "bash", "dash", "zsh", "ksh", "ash", "fish"}

// shellScript reports whether argv[i] is the script of a shell's -c.
func shellScript(argv []string, i int) bool {
	if i < 2 || !slices.Contains(shells, path.Base(argv[0])) {
		return false
	}
	for _, a := range argv[1:i] {
		if !strings.HasPrefix(a, "-") || a == "--" {
			return false
		}
	}
	f := argv[i-1]
	return strings.HasPrefix(f, "-") && !strings.HasPrefix(f, "--") && strings.Contains(f, "c")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func expand(tmpl string, project, vars map[string]string, withVars bool, quote func(string) string) (string, error) {
	return eachRef(tmpl, func(ref string) (string, error) {
		ns, name, _ := strings.Cut(ref, ".")
		var v string
		switch {
		case ns == "project":
			var ok bool
			if v, ok = project[name]; !ok {
				return "", fmt.Errorf("{{%s}}: the project has no %q", ref, name)
			}
		case ns == "vars" && withVars:
			raw, ok := vars[name]
			if !ok {
				return "", fmt.Errorf("{{%s}}: no var %q", ref, name)
			}
			var err error
			if v, err = expand(raw, project, nil, false, nil); err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("{{%s}}: not a template this spec may use", ref)
		}
		if quote != nil {
			v = quote(v)
		}
		return v, nil
	})
}
