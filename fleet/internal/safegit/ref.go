package safegit

import (
	"fmt"
	"strings"
)

// CheckRef is git check-ref-format's rules, in Go: name is a ref git takes.
// oneLevel allows a name with no slash (git's --allow-onelevel).
func CheckRef(name string, oneLevel bool) error {
	bad := func(why string) error { return fmt.Errorf("ref %q: %s", name, why) }
	switch {
	case name == "" || name == "@":
		return bad("not a ref name")
	case strings.HasPrefix(name, "-"):
		return bad("starts with -")
	case strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasSuffix(name, "."):
		return bad("starts or ends badly")
	case strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{"):
		return bad("has .., // or @{")
	case !oneLevel && !strings.Contains(name, "/"):
		return bad("has one level")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return bad("has a character git refuses")
		}
	}
	for _, c := range strings.Split(name, "/") {
		if strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return bad("a part starts with . or ends with .lock")
		}
	}
	return nil
}

// CheckBranch is git check-ref-format --branch: a branch name, not HEAD and no flag.
func CheckBranch(name string) error {
	if name == "HEAD" || strings.HasPrefix(name, "-") {
		return fmt.Errorf("branch %q: not a branch name", name)
	}
	if err := CheckRef("refs/heads/"+name, false); err != nil {
		return fmt.Errorf("branch %q: not a branch name", name)
	}
	return nil
}
