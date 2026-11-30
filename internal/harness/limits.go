package harness

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// Limits caps the CPU and memory of every session the supervisor starts, so
// one session's build cannot starve the host KARMAX itself runs on.
//
// Applied with a transient systemd scope (systemd-run --user --scope) when
// one can be made; otherwise sessions run unlimited and the supervisor says
// so once.
type Limits struct {
	// CPUQuota is systemd's CPUQuota: "200%" is two cores' worth.
	CPUQuota string
	// MemoryMax is systemd's MemoryMax: "4G", "512M".
	MemoryMax string
}

// Empty reports whether no limit is set.
func (l Limits) Empty() bool {
	return strings.TrimSpace(l.CPUQuota) == "" && strings.TrimSpace(l.MemoryMax) == ""
}

// scopePrefix is the argv a session's command is run under to hold it to l.
func (l Limits) scopePrefix() []string {
	p := []string{"systemd-run", "--user", "--scope", "--quiet", "--collect"}
	if v := strings.TrimSpace(l.CPUQuota); v != "" {
		p = append(p, "-p", "CPUQuota="+v)
	}
	if v := strings.TrimSpace(l.MemoryMax); v != "" {
		p = append(p, "-p", "MemoryMax="+v)
	}
	return append(p, "--")
}

// ScopeCheck reports whether a limited scope can be made here; nil means yes.
type ScopeCheck func(ctx context.Context, prefix []string) error

// checkScope runs `true` under the prefix: the cheapest proof that a user
// systemd is there and will take the properties.
func checkScope(ctx context.Context, prefix []string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append(append([]string(nil), prefix[1:]...), "true")
	out, err := exec.CommandContext(ctx, prefix[0], args...).CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return &scopeError{err: err, msg: msg}
		}
		return err
	}
	return nil
}

type scopeError struct {
	err error
	msg string
}

func (e *scopeError) Error() string { return e.err.Error() + ": " + e.msg }

// limitPrefix is the prefix sessions run under for l, or nil — with the
// reason — when limits are unset or cannot be applied.
func limitPrefix(l Limits, check ScopeCheck) ([]string, error) {
	if l.Empty() {
		return nil, nil
	}
	if check == nil {
		check = checkScope
	}
	p := l.scopePrefix()
	if err := check(context.Background(), p); err != nil {
		return nil, err
	}
	return p, nil
}

// wrapArgv runs name/argv under prefix, when there is one.
func wrapArgv(prefix []string, name string, argv []string) (string, []string) {
	if len(prefix) == 0 {
		return name, argv
	}
	out := make([]string, 0, len(prefix)+len(argv))
	out = append(out, prefix[1:]...)
	out = append(out, name)
	return prefix[0], append(out, argv...)
}

// withGuard appends the supervisor's standing guard to a session's system
// prompt. Fixed text, so it never makes a live session look changed.
func withGuard(prompt, guard string) string {
	guard = strings.TrimSpace(guard)
	if guard == "" || strings.Contains(prompt, guard) {
		return prompt
	}
	if strings.TrimSpace(prompt) == "" {
		return guard
	}
	return prompt + "\n\n" + guard
}
