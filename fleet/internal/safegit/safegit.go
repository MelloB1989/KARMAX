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
	// Untrusted are the dirs agents can write while git reads them (the
	// local-mount setup): git in a repo under one runs in Box, but for
	// the plumbing in hostWrites. See the package doc.
	Untrusted []string
	Box       Box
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
	"gpg.ssh.program=false", "gpg.x509.program=false", "diff.ignoreSubmodules=all", "status.submoduleSummary=false",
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

// URLProtocol is the transport git takes for url: file for a path or file://, ssh for user@host:path or ssh://,
// else url's scheme.
func URLProtocol(url string) string {
	if scheme, _, ok := strings.Cut(url, "://"); ok && scheme != "" && !strings.ContainsAny(scheme, "/:@") {
		return strings.ToLower(scheme)
	}
	colon := strings.IndexByte(url, ':')
	if colon > 0 && !strings.Contains(url[:colon], "/") {
		return "ssh"
	}
	return "file"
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
// diff, log or show, and --ignore-submodules=all after a diff or status.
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
	case "diff":
		full = append(full, "--no-ext-diff", "--no-textconv", "--ignore-submodules=all")
	case "log", "show":
		full = append(full, "--no-ext-diff", "--no-textconv")
	case "status":
		full = append(full, "--ignore-submodules=all")
	}
	return append(full, args[i+1:]...)
}

// afterGate is a test's hook between the gate and git: the race lost.
var afterGate func(dir string)

// Command is git args in dir, once dir's repo has passed the gate, on the
// git dir and work tree the gate read: in the box when the repo is
// untrusted, else on this host. The caller sets Stdout and Stderr.
func Command(ctx context.Context, dir string, extra []string, args ...string) (*exec.Cmd, error) {
	r, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	if afterGate != nil {
		afterGate(dir)
	}
	o := current()
	if o.untrusted(r) && !hostWrite(args) {
		argv, err := boxArgv(ctx, o, r, dir, extra, gitArgv(r, dir, args))
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = Env()
		return cmd, nil
	}
	if !o.untrusted(r) && touchesWorkTree(args) {
		if err := nestedRepos(r); err != nil {
			return nil, err
		}
	}
	return hostCommand(ctx, r, dir, extra, args), nil
}

// hostCommand is git args on this host, on r.
func hostCommand(ctx context.Context, r repo, dir string, extra []string, args []string) *exec.Cmd {
	argv := gitArgv(r, dir, args)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = Env(append(r.gitEnv(), extra...)...)
	return cmd
}

// gitArgv is git's whole command line on r, from "git".
func gitArgv(r repo, dir string, args []string) []string {
	return append(append([]string{"git", "-C", dir}, r.gitFlags()...), Args(args...)...)
}

// Argv is the whole command line for a runner that takes an argv and no env,
// once dir's repo has passed the gate: docker exec into the box for an
// untrusted repo, else env(1), which unsets fleetd's GIT_* and sets Env's.
func Argv(dir string, args ...string) ([]string, error) {
	r, err := resolve(dir)
	if err != nil {
		return nil, err
	}
	o := current()
	if o.untrusted(r) && !hostWrite(args) {
		ctx, cancel := context.WithTimeout(context.Background(), BoxTimeout)
		defer cancel()
		return boxArgv(ctx, o, r, dir, nil, gitArgv(r, dir, args))
	}
	if !o.untrusted(r) && touchesWorkTree(args) {
		if err := nestedRepos(r); err != nil {
			return nil, err
		}
	}
	argv := []string{"env"}
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			argv = append(argv, "-u", k)
		}
	}
	return append(append(append(argv, vars()...), r.gitEnv()...), gitArgv(r, dir, args)...), nil
}
