package safegit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
)

// Options are fleetd's own choices; the zero value is safe.
type Options struct {
	Protocols  string                          // GIT_ALLOW_PROTOCOL; "ssh:https" when empty
	SSHCommand string                          // fleetd's own ssh command for git, if any
	Alert      func(repo, reason string)       // a refused repo, once per repo per hour
	Warn       func(repo, reason string)       // a planted hook (it never runs), once per repo per hour
	Trusted    func(repo string) (Trust, bool) // what the operator trusted of a repo's config
	// Untrusted is set where agents can write the repos while git reads
	// them (the local-mount setup): see the package doc's TOCTOU note.
	// TODO: run read-only commands in a throwaway container then.
	Untrusted bool
}

var opts atomic.Pointer[Options]

// Configure sets the Options every later call uses.
func Configure(o Options) {
	opts.Store(&o)
	Retrusted()
}

func current() Options {
	if o := opts.Load(); o != nil {
		return *o
	}
	return Options{}
}

// overrides go on every call, before the subcommand.
var overrides = []string{
	"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.pager=cat", "core.editor=true",
	"core.askPass=", "core.gitProxy=", "log.showSignature=false", "gpg.program=false",
	"commit.gpgSign=false", "tag.gpgSign=false", "credential.helper=", "protocol.file.allow=never",
	"protocol.ext.allow=never", "uploadpack.packObjectsHook=", "diff.external=", "submodule.recurse=false",
	"fetch.recurseSubmodules=false", "maintenance.auto=false", "gc.auto=0", "safe.bareRepository=explicit",
}

// Env is the environment for git: fleetd's own, without any GIT_* of it, and
// the variables that keep git from reading global config or starting a program.
func Env(extra ...string) []string {
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "SSH_ASKPASS=") {
			env = append(env, kv)
		}
	}
	return append(append(env, vars()...), extra...)
}

// ChildEnv is base for a program that runs git itself (worktrunk): no GIT_*
// of base's, Env's variables, and the overrides as GIT_CONFIG_COUNT/KEY/VALUE.
func ChildEnv(base []string, extra ...string) []string {
	env := []string{}
	for _, kv := range base {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "SSH_ASKPASS=") {
			env = append(env, kv)
		}
	}
	env = append(env, vars()...)
	kvs := append(slices.Clone(overrides), "core.sshCommand="+sshCommand())
	env = append(env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(kvs)))
	for i, kv := range kvs {
		k, v, _ := strings.Cut(kv, "=")
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, k), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, v))
	}
	return append(env, extra...)
}

func sshCommand() string {
	if ssh := current().SSHCommand; ssh != "" {
		return ssh
	}
	return "ssh" // not the repo's
}

func vars() []string {
	o := current()
	proto := o.Protocols
	if proto == "" {
		proto = "ssh:https"
	}
	v := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=true", "SSH_ASKPASS=", "GIT_PAGER=cat", "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true",
		"GIT_EXTERNAL_DIFF=", "GIT_PROTOCOL_FROM_USER=0", "GIT_ALLOW_PROTOCOL=" + proto, "GIT_NO_REPLACE_OBJECTS=1",
		"GIT_NO_LAZY_FETCH=1"}
	if o.SSHCommand != "" {
		v = append(v, "GIT_SSH_COMMAND="+o.SSHCommand)
	}
	return v
}

// Args is git's argv after "git": the overrides, then args (which may start
// with -c pairs of the caller's), with --no-ext-diff --no-textconv after a
// diff, log or show.
func Args(args ...string) []string {
	full := []string{"--no-pager"}
	for _, kv := range overrides {
		full = append(full, "-c", kv)
	}
	full = append(full, "-c", "core.sshCommand="+sshCommand())
	i := 0
	for i+1 < len(args) && args[i] == "-c" {
		i += 2 // the caller's own -c, before the subcommand
	}
	if i >= len(args) {
		return append(full, args...)
	}
	full = append(full, args[:i+1]...)
	switch args[i] {
	case "diff", "log", "show":
		full = append(full, "--no-ext-diff", "--no-textconv")
	}
	return append(full, args[i+1:]...)
}

// Command is git args in dir, once dir's repo has passed the gate, on the
// git dir and work tree the gate read. The caller sets Stdout and Stderr;
// Env holds Env(extra...).
func Command(ctx context.Context, dir string, extra []string, args ...string) (*exec.Cmd, error) {
	r, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	argv := append(append([]string{"-C", dir}, r.gitFlags()...), Args(args...)...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Env = Env(append(r.gitEnv(), extra...)...)
	return cmd, nil
}

// Argv is the whole command line for a runner that takes an argv and no env,
// once dir's repo has passed the gate: env(1) unsets fleetd's GIT_* and sets
// Env's.
func Argv(dir string, args ...string) ([]string, error) {
	r, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	argv := []string{"env"}
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			argv = append(argv, "-u", k)
		}
	}
	argv = append(append(append(argv, vars()...), r.gitEnv()...), "git", "-C", dir)
	return append(append(argv, r.gitFlags()...), Args(args...)...), nil
}
