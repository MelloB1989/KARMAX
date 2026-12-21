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
// that names a program, and git runs it; so can a nested repo's config,
// which git reads when it looks into a populated gitlink. The gate alone is
// therefore safe only where nothing can write a repo while fleetd's git runs
// in it: on remote runners, where fleetd's host holds the only copy.
//
// Where agents on fleetd's host mount the code read-write, its dirs are
// Options.Untrusted, and git there runs in the box: a long-lived container
// with no network, no secrets, none of fleetd's environment, a read-only
// root and the code mounted read-only, as a uid that is not root, through
// docker exec with a time limit and a cap on its output. A program the repo
// names runs there, and can read the code and write only the box's /tmp.
// What git writes goes to a Scratch: an index and an object dir in that
// /tmp, whose objects Keep unpacks into the repo. The repo itself is
// written only on this host, by plumbing that reads no filter or driver
// (hostWrite: update-ref, symbolic-ref, worktree remove|unlock|prune, and
// Keep's unpack-objects).
//
// On this host, a command that reads the work tree first gates every repo
// nested in it, and every call passes --ignore-submodules=all where git
// takes it.
package safegit
