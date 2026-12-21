// Package safegit is the one way fleetd runs git on its host, in repos whose
// .git an agent can write: a scrubbed environment, -c overrides that turn off
// every config-driven program, and a gate that refuses a repo whose own config
// names one.
//
// The gate finds the repo as git would, refuses one git would not take as it
// is, and then tells git which repo it is (--git-dir, --work-tree,
// GIT_COMMON_DIR, safe.bareRepository=explicit), so git reads no other
// config than the gate did. It reads every config file git may read (the
// repo's, and each worktree's config.worktree), hashes their bytes on every
// call and parses those same bytes; a file that is there but cannot be read
// is a refusal.
//
// # The window between the gate's read and git's
//
// Git reads the config again when it starts, after the gate has read it. A
// process that can write the repo in between can swap a clean config for one
// that names a program, and git runs it. The gate is therefore safe only
// where nothing can write a repo's git dir while fleetd's git runs in it:
// true where agents run on remote runners and fleetd's host holds the only
// copy it runs git in. Where agents mount the shared code and write it
// while fleetd reads it (the local-mount setup), callers set
// Options.Untrusted; the -c overrides and the environment still turn off
// fsmonitor, hooks, pagers, editors, ssh, credential helpers, external
// diffs and textconv whatever the config says, but filters, merge drivers
// and url rewrites are left to the gate. Running read-only commands for
// such trees in a throwaway container (no network, read-only, nobody's
// uid) is still to do.
package safegit
