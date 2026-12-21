package views

import (
	"fmt"
	"strings"
)

// Templates are plain substitution: {{project.<name>}} from the caller's
// project values and {{vars.<name>}} from the spec's vars, nothing else.

// eachRef calls f on every {{ref}} in s, trimmed, and fails on an unclosed one.
func eachRef(s string, f func(ref string) (string, error)) (string, error) {
	var b strings.Builder
	for {
		i := strings.Index(s, "{{")
		if i < 0 {
			b.WriteString(s)
			return b.String(), nil
		}
		j := strings.Index(s[i:], "}}")
		if j < 0 {
			return "", fmt.Errorf("unclosed {{ in %q", s)
		}
		b.WriteString(s[:i])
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
	return expand(tmpl, project, s.Vars, true)
}

func expand(tmpl string, project, vars map[string]string, withVars bool) (string, error) {
	return eachRef(tmpl, func(ref string) (string, error) {
		ns, name, _ := strings.Cut(ref, ".")
		switch {
		case ns == "project":
			v, ok := project[name]
			if !ok {
				return "", fmt.Errorf("{{%s}}: the project has no %q", ref, name)
			}
			return v, nil
		case ns == "vars" && withVars:
			v, ok := vars[name]
			if !ok {
				return "", fmt.Errorf("{{%s}}: no var %q", ref, name)
			}
			return expand(v, project, nil, false)
		}
		return "", fmt.Errorf("{{%s}}: not a template this spec may use", ref)
	})
}
