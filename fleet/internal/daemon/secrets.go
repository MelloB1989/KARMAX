package daemon

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Secrets the operator hands agents for a task. fleetd keeps them sealed on
// the ledger (internal/vault) and an agent reads one only while it is
// granted, to the agent, its task or the task's project, and only on a task
// the operator, an operator's session or the orchestrator gave it: never on
// a member's. An agent gets a value only in a command's environment
// (fleetctl secret exec), a job only in its env file (JobSecretEnv). A value
// is never logged, put in an event or an error, or listed.

// ErrForbidden is a read the rules refuse.
var ErrForbidden = errors.New("forbidden")

// ErrNoGrant is a revoke of a grant there is not.
var ErrNoGrant = errors.New("no such grant")

// maxSecret is the largest value fleetd keeps: an API key or an SSH key,
// not a file.
const maxSecret = 64 << 10

var secretName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// envVar is an environment variable's name.
var envVar = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func checkSecretName(name string) error {
	if !secretName.MatchString(name) {
		return fmt.Errorf("%w: secret name %q: letters, digits, '.', '_' and '-', at most 64", ErrBadInput, name)
	}
	return nil
}

// minSecret is the shortest value redaction covers: a shorter one is too
// common a string to cut from every message and log.
const minSecret = 8

// SecretPut stores a value under a name, replacing one before it. A value
// shorter than minSecret is refused unless allowShort, and then stored with
// a warning that it is never redacted.
func (f *Fleet) SecretPut(name string, value []byte, allowShort bool, now time.Time) (warning string, err error) {
	if err := checkSecretName(name); err != nil {
		return "", err
	}
	if len(value) == 0 || len(value) > maxSecret {
		return "", fmt.Errorf("%w: a secret is 1 byte to %d KiB (this one is %d bytes)", ErrBadInput, maxSecret>>10, len(value))
	}
	short := tooShort(value)
	if short && !allowShort {
		return "", fmt.Errorf("%w: secret %s is under %d bytes, too short to redact from messages and logs: put a longer one, or pass --allow-short to keep it unredacted",
			ErrBadInput, name, minSecret)
	}
	sealed, err := f.vault.Seal(name, value)
	if err != nil {
		return "", err
	}
	if err := f.db.PutSecret(name, sealed, now); err != nil {
		return "", err
	}
	f.event("", "fleet.secret.put", "", map[string]any{"secret": name, "size": len(value), "short": short})
	if short {
		return shortWarning(name), nil
	}
	return "", nil
}

func tooShort(value []byte) bool { return len(bytes.TrimSpace(value)) < minSecret }

func shortWarning(name string) string {
	return fmt.Sprintf("secret %s is under %d bytes: it is never redacted from messages or job logs", name, minSecret)
}

// SecretWarning is what a grant of a secret should warn of: "" unless its
// value is too short to redact.
func (f *Fleet) SecretWarning(name string) string {
	v, err := f.openSecret(name)
	if err != nil {
		return ""
	}
	defer clear(v)
	if tooShort(v) {
		return shortWarning(name)
	}
	return ""
}

// Secrets is every secret's name, grants and last read: never a value.
func (f *Fleet) Secrets(now time.Time) ([]ledger.SecretInfo, error) { return f.db.Secrets(now) }

// SecretGrant lets an agent, or whoever works a task, read a secret; for
// ttl when it is not 0. A task's grant ends when the task closes. One given
// ahead, to an id no task has yet, opens only for a task of the granter's side.
// A task a project's lead gave is refused: the lead steers its agent, so the
// granter says that is meant (SecretGrantLead).
func (f *Fleet) SecretGrant(name, task, agent, by string, ttl time.Duration, now time.Time) error {
	return f.secretGrant(name, task, agent, by, ttl, now, false)
}

// SecretGrantLead is SecretGrant for a granter who knows that a project's lead gave the task.
func (f *Fleet) SecretGrantLead(name, task, agent, by string, ttl time.Duration, now time.Time) error {
	return f.secretGrant(name, task, agent, by, ttl, now, true)
}

func (f *Fleet) secretGrant(name, task, agent, by string, ttl time.Duration, now time.Time, toLead bool) error {
	if (task == "") == (agent == "") {
		return fmt.Errorf("%w: grant to a task or an agent, one of them", ErrBadInput)
	}
	if agent != "" {
		if err := f.known(agent); err != nil {
			return fmt.Errorf("%w: %v", ErrBadInput, err)
		}
	}
	ahead := false
	if task != "" {
		f.runMu.Lock() // no run takes the id between the look and the grant
		defer f.runMu.Unlock()
		// A task not yet run may be granted ahead; a closed one is over.
		t, err := f.db.Task(task)
		if ahead = errors.Is(err, sql.ErrNoRows); err != nil && !ahead {
			return err
		}
		if !ahead && !t.Closed.IsZero() {
			return fmt.Errorf("%w: task %s is closed", ErrConflict, task)
		}
		if !ahead && !toLead && !t.AdminWork {
			if p, err := f.leadProject(t.Assigner); err != nil {
				return err
			} else if p != "" {
				return fmt.Errorf("%w: nothing is granted yet: task %s is not your side's, %s (the lead of project %s) gave it to %s, and the grant would open secret %s to them. If you mean that, grant it again with --yes; to give it to the whole project, use --project %s; else use another task id",
					ErrConflict, task, t.Assigner, p, t.Agent, name, p)
			}
		}
	}
	return f.addGrant(ledger.Grant{Secret: name, Task: task, Agent: agent, By: by, Granted: now, Ahead: ahead}, ttl)
}

// sameSide says a task given by from is one the granter by meant when it
// granted ahead: the operator's side (the operator, their sessions, the
// orchestrator) is one, and each project's lead its own.
func (f *Fleet) sameSide(by, from string) (bool, error) {
	if strings.Contains(from, "@") {
		return ledger.OwnedBy(from, by), nil
	}
	giver, err := f.leadProject(from)
	if err != nil {
		return false, err
	}
	granter, err := f.leadProject(by)
	return err == nil && from != "" && giver == granter, err
}

// endGrantsAhead ends the grants given ahead to a task's id that somebody
// not of the granter's side took, and tells each granter. checkGrant refuses
// them anyway, so one it could not end stays shut.
func (f *Fleet) endGrantsAhead(task, from string, now time.Time) {
	gs, err := f.db.GrantsAhead(task)
	if err != nil {
		f.Log("ledger: grants to %s: %v", task, err)
		return
	}
	for _, g := range gs {
		if ok, err := f.sameSide(g.By, from); err != nil || ok {
			if err != nil {
				f.Log("ledger: grant of %s to %s: %v", g.Secret, task, err)
			}
			continue
		}
		if ok, err := f.db.Revoke(g.Secret, task, "", ""); err != nil || !ok {
			if err != nil {
				f.Log("ledger: grant of %s to %s: %v", g.Secret, task, err)
			}
			continue
		}
		f.event("", "fleet.secret.revoke", "", map[string]any{"secret": g.Secret, "id": task, "taken_by": from}) // no "task": who took it does not see this
		f.tellGranter(g.By, fmt.Sprintf("Your grant of secret %s to task %s has ended unused: %s took that task id first. Grant it again under another id.", g.Secret, task, from), now)
	}
}

// tellGranter leaves a line for whoever made a grant: in their inbox, or
// held for the orchestrator until the next tick, for this runs under an
// agent's lock.
func (f *Fleet) tellGranter(by, text string, now time.Time) {
	r := ledger.Relay{From: fleetdAgent, To: by, Text: f.redactSecrets(text), At: now, Delivered: true}
	if by == f.cfg.Orchestrator.Name {
		id, err := f.db.BeginRelay(r)
		if err == nil {
			err = f.db.HoldRelay(id)
		}
		f.logErr("tell "+by, err)
		return
	}
	if !f.inbox(by) {
		r.To = ledger.Operator
	}
	f.logErr("tell "+r.To, f.db.AddRelay(r))
}

func (f *Fleet) logErr(what string, err error) {
	if err != nil {
		f.Log("ledger: %s: %v", what, err)
	}
}

// SecretGrantProject lets whoever works an open task of a project read a
// secret; for ttl when it is not 0.
func (f *Fleet) SecretGrantProject(name, project, by string, ttl time.Duration, now time.Time) error {
	if err := checkProject(project); err != nil {
		return err
	}
	if !f.db.HasTaskProjects() {
		return fmt.Errorf("%w: this ledger files no task under a project (no tasks.project), so a project grant would match nothing: grant to a task or an agent", ErrConflict)
	}
	if _, err := f.db.Project(project); err != nil {
		return notFoundProject(err)
	}
	return f.addGrant(ledger.Grant{Secret: name, Project: project, By: by, Granted: now}, ttl)
}

func (f *Fleet) addGrant(g ledger.Grant, ttl time.Duration) error {
	if ttl < 0 {
		return fmt.Errorf("%w: a ttl is positive", ErrBadInput)
	}
	if ttl > 0 {
		g.Expires = g.Granted.Add(ttl)
	}
	if err := f.db.AddGrant(g); err != nil {
		return err
	}
	// "id", not "task": a lead or a guest who has, or takes, that id does not see this.
	f.event(g.Agent, "fleet.secret.grant", "", map[string]any{"secret": g.Secret, "id": g.Task, "agent": g.Agent,
		"project": g.Project, "expires": g.Expires})
	return nil
}

// SecretRevoke ends a grant to a task or an agent.
func (f *Fleet) SecretRevoke(name, task, agent string) error {
	if (task == "") == (agent == "") {
		return fmt.Errorf("%w: revoke from a task or an agent, one of them", ErrBadInput)
	}
	return f.revoke(name, task, agent, "")
}

// SecretRevokeProject ends a grant to a project.
func (f *Fleet) SecretRevokeProject(name, project string) error {
	if err := checkProject(project); err != nil {
		return err
	}
	return f.revoke(name, "", "", project)
}

func (f *Fleet) revoke(name, task, agent, project string) error {
	ok, err := f.db.Revoke(name, task, agent, project)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s is not granted to %s", ErrNoGrant, name, cmp.Or(task, agent, project))
	}
	f.event(agent, "fleet.secret.revoke", "", map[string]any{"secret": name, "id": task, "agent": agent, "project": project})
	return nil
}

func checkProject(project string) error {
	if !secretName.MatchString(project) {
		return fmt.Errorf("%w: project %q: letters, digits, '.', '_' and '-', at most 64", ErrBadInput, project)
	}
	return nil
}

// SecretRemove drops a secret and its grants.
func (f *Fleet) SecretRemove(name string) error {
	ok, err := f.db.RemoveSecret(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ledger.ErrNoSecret, name)
	}
	f.event("", "fleet.secret.rm", "", map[string]any{"secret": name})
	return nil
}

// SecretRead is a secret's value for an agent's exec, whose name the
// caller has verified. The rest is the ledger's word, not the agent's: its
// task is the one fleetd gave it, open, assigned by someone who may hand out
// secrets, and the secret is granted to the agent, that task or its project.
// Every read is a release in the audit log, written before the value is
// opened (no log, no value), and an event; so is every refusal an event.
// None carries the value.
func (f *Fleet) SecretRead(agent, name string, now time.Time) ([]byte, error) {
	task, project, err := f.secretScope(agent)
	if err == nil {
		err = f.checkGrant(name, agent, task, project, now)
	}
	if err == nil {
		err = f.release([]ledger.Release{{At: now, Secret: name, Agent: agent, Task: task, Project: project, Via: "exec"}})
	}
	var value []byte
	if err == nil {
		value, err = f.openSecret(name)
	}
	if err != nil {
		f.event(agent, "fleet.secret.denied", "", map[string]any{"secret": name, "task": task, "error": err.Error()})
		return nil, err
	}
	if err := f.db.SecretRead(name, agent, task, now); err != nil {
		f.Log("ledger: secret read: %v", err)
	}
	f.event(agent, "fleet.secret.read", "", map[string]any{"secret": name, "task": task, "project": project})
	return value, nil
}

// secretScope is the agent's open task, when it may use secrets, and that
// task's project ("" when none is known).
func (f *Fleet) secretScope(agent string) (task, project string, err error) {
	if task, err = f.mayUseSecrets(agent); err != nil {
		return task, "", err
	}
	if look := f.secretsState().project(); look != nil {
		if p, ok := look(task); ok {
			project = p
		}
	}
	if t, err := f.db.Task(task); err == nil && !t.AdminWork {
		project = f.leadWork(t) // a lead's task: its project's grants
	}
	return task, project, nil
}

// checkGrant is nil when a secret is granted to the agent, task or project
// now.
func (f *Fleet) checkGrant(name, agent, task, project string, now time.Time) error {
	grantee, granted := agent, task
	t, err := f.db.Task(task)
	if err == nil && !t.AdminWork {
		grantee = "" // a lead's task: a grant to its agent is for the operator's work, not this
	}
	ahead, aerr := f.db.GrantsAhead(task)
	if aerr != nil {
		return aerr
	}
	for _, g := range ahead {
		if g.Secret != name {
			continue
		}
		same := false
		if err == nil {
			if same, err = f.sameSide(g.By, t.Assigner); err != nil {
				return err
			}
		}
		if !same {
			granted = "" // given ahead for somebody else's task of this id
		}
	}
	ok, err := f.db.Granted(name, grantee, granted, project, now)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s is not granted to %s, its task %s or the task's project", ErrForbidden, name, agent, task)
	}
	return nil
}

func (f *Fleet) openSecret(name string) ([]byte, error) {
	sealed, err := f.db.SealedSecret(name)
	if err != nil {
		return nil, err
	}
	return f.vault.Open(name, sealed)
}

// mayUseSecrets is the agent's open task when that task lets it use secrets:
// one the operator, an operator's session or the orchestrator gave it, or a
// project's lead (its project's and its task's grants only: secretScope).
func (f *Fleet) mayUseSecrets(agent string) (string, error) {
	if err := f.known(agent); err != nil {
		return "", fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	task := f.State(agent).Task
	if task == "" {
		return "", fmt.Errorf("%w: %s has no task", ErrForbidden, agent)
	}
	t, err := f.db.Task(task)
	if err != nil || t.Agent != agent || !t.Closed.IsZero() {
		return task, fmt.Errorf("%w: %s has no open task", ErrForbidden, agent)
	}
	if !t.AdminWork && f.leadWork(t) == "" || f.Sandbox(agent) {
		return task, fmt.Errorf("%w: task %s is not the operator's work (assigned by %s): its agent may not use the operator's secrets",
			ErrForbidden, task, cmp.Or(t.Assigner, "nobody on record"))
	}
	return task, nil
}

// redactSecrets is the one hook on the message path: every stored secret's
// value in a message is replaced with [secret:<name>] before the message is
// stored or delivered. It covers every secret, granted or not — an agent that
// read one before a revoke still knows it — and each long line of a
// multi-line value (part of a key is still a leak).
func (f *Fleet) redactSecrets(text string) string {
	r, err := f.secretRedactor()
	if err != nil {
		f.Log("redact: %v", err)
	}
	return r.Redact(text)
}

// redactor replaces secret values, and their base64 and URL-escaped forms,
// with [secret:<name>]: at each point the longest needle that starts there.
// It is an Aho-Corasick automaton over its needles, so a cut is one pass.
type redactor struct {
	ns    []needle
	nodes []acNode
}

type needle struct{ value, repl []byte }

// acNode is a trie node: most have one child (c, next), a branch the rest
// in more; out is the longest needle ending here, -1 for none.
type acNode struct {
	c                 byte
	next, fail, depth int32
	out               int32
	more              map[byte]int32
}

func (r *redactor) child(n int32, c byte) int32 {
	nd := &r.nodes[n]
	if nd.next != 0 && nd.c == c {
		return nd.next
	}
	if nd.more != nil {
		return nd.more[c]
	}
	return 0
}

// build makes the automaton from ns.
func (r *redactor) build() {
	r.nodes = []acNode{{out: -1}}
	for k, n := range r.ns {
		at := int32(0)
		for _, c := range n.value {
			next := r.child(at, c)
			if next == 0 {
				next = int32(len(r.nodes))
				r.nodes = append(r.nodes, acNode{depth: r.nodes[at].depth + 1, out: -1})
				if nd := &r.nodes[at]; nd.next == 0 {
					nd.c, nd.next = c, next
				} else {
					if nd.more == nil {
						nd.more = map[byte]int32{}
					}
					nd.more[c] = next
				}
			}
			at = next
		}
		r.nodes[at].out = int32(k)
	}
	queue := []int32{0}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		r.children(at, func(c byte, ch int32) {
			f := int32(0)
			if at != 0 {
				f = r.step(r.nodes[at].fail, c)
			}
			r.nodes[ch].fail = f
			if r.nodes[ch].out < 0 {
				r.nodes[ch].out = r.nodes[f].out
			}
			queue = append(queue, ch)
		})
	}
}

func (r *redactor) children(n int32, fn func(byte, int32)) {
	nd := r.nodes[n]
	if nd.next != 0 {
		fn(nd.c, nd.next)
	}
	for c, ch := range nd.more {
		fn(c, ch)
	}
}

// step is the state after c from at.
func (r *redactor) step(at int32, c byte) int32 {
	for {
		if next := r.child(at, c); next != 0 {
			return next
		}
		if at == 0 {
			return 0
		}
		at = r.nodes[at].fail
	}
}

// secretRedactor snapshots every stored secret for redaction. On an error it
// still covers the secrets it could read; a job does not start on one.
func (f *Fleet) secretRedactor() (*redactor, error) {
	r := &redactor{}
	sealed, err := f.db.SealedSecrets()
	if err != nil {
		return r, fmt.Errorf("list secrets: %w", err)
	}
	seen := map[string]bool{}
	add := func(v, name string) {
		if !seen[v] {
			seen[v] = true
			r.ns = append(r.ns, needle{[]byte(v), []byte("[secret:" + name + "]")})
		}
	}
	var errs []error
	// People's Claude tokens are blanked too, under a name that is no secret's (claudeTokenVault).
	tokens, err := f.db.SealedClaudeTokens()
	if err != nil {
		errs = append(errs, fmt.Errorf("list Claude tokens: %w", err))
	}
	for login, s := range tokens {
		sealed[claudeTokenVault(login)] = s
	}
	for name, s := range sealed {
		v, err := f.vault.Open(name, s)
		if err != nil {
			errs = append(errs, fmt.Errorf("secret %s: %w", name, err))
			continue
		}
		if strings.HasPrefix(name, claudeTokenPrefix) {
			name = "claude-token" // whose it is, is nobody's to read
		}
		whole := strings.TrimSpace(string(v))
		var parts []string
		if len(whole) >= minSecret {
			parts = append(parts, whole)
		}
		if strings.Contains(whole, "\n") {
			for _, line := range strings.Split(whole, "\n") {
				if line = strings.TrimSpace(line); len(line) >= 20 {
					parts = append(parts, line)
				}
			}
		}
		for _, p := range parts {
			add(p, name)
			for _, e := range []string{base64.RawStdEncoding.EncodeToString([]byte(p)), base64.RawURLEncoding.EncodeToString([]byte(p)),
				url.QueryEscape(p), url.PathEscape(p)} {
				add(e, name)
			}
		}
	}
	slices.SortFunc(r.ns, func(a, b needle) int { return len(b.value) - len(a.value) }) // the whole before its parts
	r.build()
	return r, errors.Join(errs...)
}

// Redact replaces every needle in text.
func (r *redactor) Redact(text string) string {
	out, _ := r.cut([]byte(text), true)
	return string(out)
}

// hold is how many bytes at the end of b could still begin a needle.
func (r *redactor) hold(b []byte) int {
	at := int32(0)
	for _, c := range b {
		at = r.step(at, c)
	}
	return int(r.nodes[at].depth)
}

// cut redacts b and says how many bytes of b it took: all of b when final,
// else all but the end that could still begin a needle, so a stream never
// cuts one in two. A match is taken once no needle that began at or before
// it is still being read, and the scan starts afresh after it.
func (r *redactor) cut(b []byte, final bool) ([]byte, int) {
	if len(r.nodes) == 0 {
		return b, len(b)
	}
	var out []byte
	last, at := 0, int32(0)
	ms, me, mk := -1, 0, int32(0) // the match held: b[ms:me], needle mk
	for i := 0; ; {
		if i < len(b) {
			at = r.step(at, b[i])
			i++
			if k := r.nodes[at].out; k >= 0 { // the longest needle ending here starts first
				if s := i - len(r.ns[k].value); ms < 0 || s < ms || s == ms && i > me {
					ms, me, mk = s, i, k
				}
			}
		} else if ms < 0 || !final {
			break
		}
		if ms >= 0 && (i-int(r.nodes[at].depth) > ms || i == len(b) && final) {
			out = append(append(out, b[last:ms]...), r.ns[mk].repl...)
			last, i, at, ms = me, me, 0, -1
		}
	}
	safe := len(b)
	if !final {
		safe -= int(r.nodes[at].depth)
	}
	if last < safe {
		out = append(out, b[last:safe]...)
	}
	return out, max(last, safe)
}
