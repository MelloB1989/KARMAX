package daemon

import (
	"bytes"
	"cmp"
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
// ttl when it is not 0. A task's grant ends when the task closes.
func (f *Fleet) SecretGrant(name, task, agent, by string, ttl time.Duration, now time.Time) error {
	if (task == "") == (agent == "") {
		return fmt.Errorf("%w: grant to a task or an agent, one of them", ErrBadInput)
	}
	if agent != "" {
		if err := f.known(agent); err != nil {
			return fmt.Errorf("%w: %v", ErrBadInput, err)
		}
	}
	if task != "" {
		// A task not yet run may be granted ahead; a closed one is over.
		if t, err := f.db.Task(task); err == nil && !t.Closed.IsZero() {
			return fmt.Errorf("%w: task %s is closed", ErrConflict, task)
		}
	}
	return f.addGrant(ledger.Grant{Secret: name, Task: task, Agent: agent, By: by, Granted: now}, ttl)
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
	f.event(g.Agent, "fleet.secret.grant", "", map[string]any{"secret": g.Secret, "task": g.Task, "agent": g.Agent,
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
	f.event(agent, "fleet.secret.revoke", "", map[string]any{"secret": name, "task": task, "agent": agent, "project": project})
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
	return task, project, nil
}

// checkGrant is nil when a secret is granted to the agent, task or project
// now.
func (f *Fleet) checkGrant(name, agent, task, project string, now time.Time) error {
	ok, err := f.db.Granted(name, agent, task, project, now)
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

// mayUseSecrets is the agent's open task when that task lets it use secrets
// (and memory, and the gateway): one the operator, an operator's session or
// the orchestrator gave it.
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
	if !t.AdminWork || f.Sandbox(agent) {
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
// with [secret:<name>]; its needles are the longest first.
type redactor struct{ ns []needle }

// needle is one value; fail is its KMP failure function, for hold.
type needle struct {
	value, repl []byte
	fail        []int32
}

func newNeedle(value, repl []byte) needle {
	fail := make([]int32, len(value))
	for i, k := 1, int32(0); i < len(value); i++ {
		for k > 0 && value[i] != value[k] {
			k = fail[k-1]
		}
		if value[i] == value[k] {
			k++
		}
		fail[i] = k
	}
	return needle{value: value, repl: repl, fail: fail}
}

// tail is the length of the longest suffix of b that is a proper prefix of n.
func (n needle) tail(b []byte) int {
	if len(b) >= len(n.value) {
		b = b[len(b)-len(n.value)+1:]
	}
	k := int32(0)
	for _, c := range b {
		for k > 0 && c != n.value[k] {
			k = n.fail[k-1]
		}
		if c == n.value[k] {
			k++
		}
		if int(k) == len(n.value) {
			k = n.fail[k-1]
		}
	}
	return int(k)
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
			r.ns = append(r.ns, newNeedle([]byte(v), []byte("[secret:"+name+"]")))
		}
	}
	var errs []error
	for name, s := range sealed {
		v, err := f.vault.Open(name, s)
		if err != nil {
			errs = append(errs, fmt.Errorf("secret %s: %w", name, err))
			continue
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
	return r, errors.Join(errs...)
}

// Redact replaces every needle in text.
func (r *redactor) Redact(text string) string {
	out, _ := r.cut([]byte(text), true)
	return string(out)
}

// hold is how many bytes at the end of b a stream keeps back: the longest
// that could still begin a needle, so none is cut in two.
func (r *redactor) hold(b []byte) int {
	h := 0
	for _, n := range r.ns {
		h = max(h, n.tail(b))
	}
	return h
}

// cut redacts b up to all but hold(b) bytes of it (all of it when final)
// and says how many bytes of b it took; a needle starting in what it takes
// ends inside b. At each point the longest needle there wins. It is one pass:
// each needle's next place is found once and looked for again only after
// the cut passes it.
func (r *redactor) cut(b []byte, final bool) ([]byte, int) {
	safe := len(b)
	if !final {
		safe -= r.hold(b)
	}
	if safe <= 0 {
		return nil, 0
	}
	next := make([]int, len(r.ns)) // -1: none from here on
	find := func(k, from int) {
		if x := bytes.Index(b[from:], r.ns[k].value); x >= 0 {
			next[k] = from + x
		} else {
			next[k] = -1
		}
	}
	for k := range r.ns {
		find(k, 0)
	}
	var out []byte
	for i := 0; ; {
		pos, at := -1, -1
		for k := range r.ns {
			if next[k] >= 0 && next[k] < i {
				find(k, i)
			}
			if next[k] >= 0 && (pos < 0 || next[k] < pos) { // the longest first, so a tie keeps it
				pos, at = next[k], k
			}
		}
		if pos < 0 || pos >= safe {
			if i < safe {
				out = append(out, b[i:safe]...)
			}
			return out, max(i, safe)
		}
		out = append(append(out, b[i:pos]...), r.ns[at].repl...)
		i = pos + len(r.ns[at].value)
	}
}
