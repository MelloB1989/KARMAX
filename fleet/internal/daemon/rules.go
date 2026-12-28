package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/check"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/rules"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// rulingState counts the reports sent back, by task.
type rulingState struct {
	mu   sync.Mutex
	back map[string]int
}

// maxSentBack is how often a task's report is sent back. The next one goes through with what it lacks noted on it: a
// report is never lost to a check its agent cannot meet, and the merge gate checks the change again.
const maxSentBack = 3

// reportCheckTimeout bounds the checks of one report, whose agent waits for the answer.
const reportCheckTimeout = 30 * time.Second

// ruleSet is the fleet's rules, read as they are now.
func (f *Fleet) ruleSet() (rules.Set, error) {
	s, err := rules.Load(f.cfg.Skills.LibraryDirs(f.cfg.Home))
	if err != nil {
		return nil, fmt.Errorf("the fleet's rules: %w", err)
	}
	return s, nil
}

// ruledSkills is a run's skills with those the rules add, and notes on the run whether the rules apply to it: they do
// to work of the operator's side and of project leads (gives), not to fleetd's own reviews, nor in a sandbox, which
// is given nothing of the library.
func (f *Fleet) ruledSkills(in *RunRequest, gives, sandbox bool) ([]string, error) {
	if in.ruled = gives && in.From != fleetdAgent && len(f.cfg.Skills.Library) > 0; !in.ruled {
		if in.Kind != "" && in.From != fleetdAgent {
			return nil, fmt.Errorf("%w: kind %q: this fleet has no rules for it (skills.library), or the run may not use them", ErrBadInput, in.Kind)
		}
		return in.Skills, nil
	}
	names, err := f.withRules(in.Skills, in.Repo, in.Kind)
	if err != nil || sandbox {
		return in.Skills, err
	}
	return names, nil
}

// withRules is names and the skills the rules give work of a kind in a repo: also those for paths it may yet touch.
func (f *Fleet) withRules(names []string, repo, kind string) ([]string, error) {
	set, err := f.ruleSet()
	if err != nil {
		return nil, err
	}
	if kinds := set.Kinds(); kind != "" && !slices.Contains(kinds, kind) {
		return nil, fmt.Errorf("%w: no rule knows the kind %q: want one of %s", ErrBadInput, kind, cmp.Or(strings.Join(kinds, ", "), "none"))
	}
	now, later := set.For(repo, kind)
	return slices.Concat(names, now.Skills(), later.Skills()), nil // taskSkills takes each once
}

// rulesBrief is what a task's brief says of the rules that apply to it.
func (f *Fleet) rulesBrief(task string) (string, error) {
	kind, ruled, err := f.db.TaskKind(task)
	if err != nil || !ruled {
		return "", err
	}
	t, err := f.db.Task(task)
	if err != nil {
		return "", err
	}
	set, err := f.ruleSet()
	if err != nil {
		return "", err
	}
	return rules.Brief(set.For(t.Repo, kind)), nil
}

// change is a task's work to check: from its base to its head, read with git.
type change struct {
	git           check.Git
	base, head    string
	task, project string
	report        check.Report
}

// owed is what a change lacks of what the rules of its repo, its kind and the paths it touched require; unchecked are
// the rules it holds by a job whose command nobody named.
func (f *Fleet) owed(ctx context.Context, now, later rules.Set, c change) (out, unchecked []string, _ error) {
	files, err := check.Changed(ctx, c.git, c.base, c.head)
	if err != nil {
		return nil, nil, err
	}
	touched := later.Touched(check.Paths(files), globMatch)
	in := slices.Concat(now, touched)
	for _, k := range in.Checks() {
		var bad []string
		switch k {
		case rules.CheckTests:
			bad, err = check.Tests(ctx, c.git, c.base, c.head, files)
		case rules.CheckReport:
			bad = c.report.Missing()
		case rules.CheckJob:
			bad, err = f.jobProof(c, in.Requiring(k))
		case rules.CheckBrowser:
			bad, err = f.browserProof(c, in.Requiring(k))
		default:
			err = fmt.Errorf("no check %q", k)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("check %s: %w", k, err)
		}
		for _, b := range bad {
			out = append(out, k+": "+b)
		}
	}
	for _, r := range in {
		if !r.NamesCommands() && (slices.Contains(r.Checks, rules.CheckJob) || slices.Contains(r.Checks, rules.CheckBrowser)) {
			unchecked = append(unchecked, r.Name)
		}
	}
	if s := touched.Skills(); len(out) > 0 && len(s) > 0 {
		out = append(out, "the change touches paths with skills of their own; read them (~/.claude/skills/<name>/SKILL.md): "+strings.Join(s, ", "))
	}
	return out, unchecked, nil
}

// doneJobs are the jobs of the change's task (its project's, when it has one) that ended 0 on its head, newest first.
// fleetd's own are not among them: they run after.
func (f *Fleet) doneJobs(c change) ([]ledger.Job, error) {
	q := ledger.JobQuery{Task: c.task, States: []string{ledger.JobDone}, Newest: true, Limit: 2000}
	if c.project != "" {
		q.Task, q.Project = "", c.project // a plan task may have had several runs
	}
	js, err := f.db.Jobs(q)
	return slices.DeleteFunc(js, func(j ledger.Job) bool {
		return j.Agent == fleetdAgent || j.Commit != c.head || j.ExitCode == nil || *j.ExitCode != 0
	}), err
}

// jobProof says why no job proves the change: every job its report names must be one of doneJobs, it names one, and
// for each rule that names commands one of them ran such a command.
func (f *Fleet) jobProof(c change, in rules.Set) ([]string, error) {
	done, err := f.doneJobs(c)
	if err != nil {
		return nil, err
	}
	if len(c.report.Jobs) == 0 {
		return []string{fmt.Sprintf("the report's tests line names no job that ended 0 on %s", shortSHA(c.head))}, nil
	}
	named := slices.DeleteFunc(slices.Clone(done), func(j ledger.Job) bool { return !slices.Contains(c.report.Jobs, j.ID) })
	var bad []string
	for _, id := range c.report.Jobs {
		if slices.ContainsFunc(named, func(j ledger.Job) bool { return j.ID == id }) {
			continue
		}
		why := "is not a job of this task"
		if j, err := f.db.GetJob(id); err == nil && (j.Task == c.task || c.project != "" && j.Project == c.project) {
			switch {
			case j.State != ledger.JobDone || j.ExitCode == nil || *j.ExitCode != 0:
				why = "did not end 0 (" + j.State + ")"
			case j.Commit == "":
				why = "ran on a worktree with uncommitted changes: commit, then run it again"
			default:
				why = "ran on " + shortSHA(j.Commit) + ", not on " + shortSHA(c.head)
			}
		} else if err != nil && !errors.Is(err, ledger.ErrNoJob) {
			return nil, err
		}
		bad = append(bad, "job "+id+" "+why)
	}
	for _, r := range in {
		if r.NamesCommands() && !slices.ContainsFunc(named, func(j ledger.Job) bool { return r.Counts(j.Cmd) }) {
			bad = append(bad, fmt.Sprintf("no job the report names ran a command that counts for rule %s on %s: run %s", r.Name, shortSHA(c.head), r.Counted()))
		}
	}
	return bad, nil
}

// maxBrowserFile is the most of a browser run's results that is read.
const maxBrowserFile = 32 << 20

// browserProof says why no browser run proves the change: for each rule, a job on its head whose command counts
// brought back results that count.
func (f *Fleet) browserProof(c change, in rules.Set) ([]string, error) {
	done, err := f.doneJobs(c)
	if err != nil {
		return nil, err
	}
	var bad []string
	for _, r := range in {
		why, err := f.browserRun(c, r, done)
		if err != nil {
			return nil, err
		}
		if why != "" && !slices.Contains(bad, why) {
			bad = append(bad, why)
		}
	}
	return bad, nil
}

func (f *Fleet) browserRun(c change, r rules.Rule, done []ledger.Job) (string, error) {
	why := fmt.Sprintf("no job that ended 0 on %s left the artifact %s", shortSHA(c.head), check.BrowserFile)
	if r.NamesCommands() {
		why = fmt.Sprintf("no job that ran a command that counts for rule %s, and ended 0 on %s, left the artifact %s: run %s", r.Name, shortSHA(c.head), check.BrowserFile, r.Counted())
	}
	for _, j := range done {
		if r.NamesCommands() && !r.Counts(j.Cmd) {
			continue
		}
		as, err := f.db.JobArtifacts(j.ID)
		if err != nil {
			return "", err
		}
		for _, a := range as {
			if path.Base(a.Name) != check.BrowserFile {
				continue
			}
			b, err := readCapped(a.Path, maxBrowserFile)
			if err == nil {
				err = check.Browser(b)
			}
			if err == nil {
				return "", nil
			}
			why = fmt.Sprintf("job %s: %v", j.ID, err)
		}
	}
	return why, nil
}

func readCapped(file string, most int64) ([]byte, error) {
	fh, err := os.Open(file)
	if err != nil {
		return nil, errors.New("its results are gone from fleetd's machine")
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, most+1))
	if err == nil && int64(len(b)) > most {
		err = fmt.Errorf("its results are over %d bytes: attach files by path, not in the json", most)
	}
	return b, err
}

// checkReport holds an agent's report to what its task owes by the rules. One that lacks something goes back to the
// agent as the error of its tell; what could not be checked, was sent back maxSentBack times or may not go back (back
// is false) goes through with a note. It looks at a report that says the work is done, and at a task's first; not at a question or a stop word.
func (f *Fleet) checkReport(ctx context.Context, from, to, text string, back bool, now time.Time) (string, error) {
	task := f.reportTask(from, now)
	if task == "" {
		return "", nil
	}
	kind, ruled, err := f.db.TaskKind(task)
	if err != nil || !ruled {
		return "", err
	}
	t, err := f.db.Task(task)
	if err != nil {
		return "", err
	}
	if !toGiver(t, &ledger.Relay{To: to}) {
		return "", nil
	}
	needs, done := readReport(text)
	rep := check.ReadReport(text)
	if needs && (rep.Branch == "" || stopWord.MatchString(strings.TrimSpace(text))) {
		return "", nil // it needs something first; a change it hands over is checked all the same
	}
	if !done && rep.Branch == "" {
		if before, err := f.db.TaskReports(task, 0); err != nil || slices.ContainsFunc(before, func(r ledger.Relay) bool { return r.Kind == ledger.KindReport }) {
			return "", err
		}
	}
	cctx, cancel := context.WithTimeout(ctx, reportCheckTimeout)
	defer cancel()
	bad, unchecked, err := f.reportOwes(cctx, t, kind, rep)
	if err != nil {
		f.Log("task %s: its report was not checked: %v", task, err)
		return "\n[fleetd] This report was not checked against the fleet's rules: " + oneLine(err.Error()), nil
	}
	note := ""
	if len(unchecked) > 0 {
		note = "\n[fleetd] command not checked: a job ended 0, but no command that counts is named by rule " + strings.Join(unchecked, ", ")
	}
	f.ruling.mu.Lock()
	defer f.ruling.mu.Unlock()
	if len(bad) == 0 {
		delete(f.ruling.back, task)
		return note, nil
	}
	if !back || f.ruling.back[task] >= maxSentBack {
		return "\n[fleetd] This report does not hold what the fleet's rules ask: " + oneLine(strings.Join(bad, "; ")) + note, nil
	}
	if f.ruling.back == nil {
		f.ruling.back = map[string]int{}
	}
	f.ruling.back[task]++
	f.event(from, "fleet.report.back", "", map[string]any{"task": task, "owes": bad, "text": clip(f.redactSecrets(text), 4000)})
	return "", fmt.Errorf("%w: your report was NOT delivered, it lacks what this task's rules ask:\n- %s\nPut it right and send the report again. If you cannot, start the report with \"blocked.\" and say why",
		ErrRefused, strings.Join(bad, "\n- "))
}

// reportOwes is what a report's change lacks, read in the canonical repo, where its agent's branch is by now.
func (f *Fleet) reportOwes(ctx context.Context, t *ledger.Task, kind string, rep check.Report) (bad, unchecked []string, _ error) {
	set, err := f.ruleSet()
	if err != nil {
		return nil, nil, err
	}
	now, later := set.For(t.Repo, kind)
	if rep.Branch == "" {
		if len(now.Checks()) == 0 {
			return nil, nil, nil // work that only read: no change, nothing owed
		}
		return rep.Missing(), nil, nil
	}
	if len(now.Checks()) == 0 && len(later.Checks()) == 0 {
		return nil, nil, nil
	}
	if t.Repo == "" {
		return nil, nil, errors.New("the task names no repo")
	}
	if err := safegit.CheckBranch(rep.Branch); err != nil {
		return nil, nil, err
	}
	project, err := f.db.TaskFiled(t.ID)
	if err != nil {
		return nil, nil, err
	}
	base := cmp.Or(slices.Concat(now, later).Base(), "main")
	if project != "" {
		base = cmp.Or(f.projectBase(project), base)
	}
	dir := f.repoDir(t.Repo)
	git := func(ctx context.Context, args ...string) (string, error) { return f.git(ctx, dir, args...) }
	commit := func(refs ...string) (sha string, err error) {
		for _, r := range refs {
			if sha, err = f.commitOf(ctx, dir, r); err == nil {
				break
			}
		}
		return sha, err
	}
	head, err := commit("refs/heads/"+rep.Branch, "refs/remotes/origin/"+rep.Branch)
	if err != nil {
		return nil, nil, fmt.Errorf("branch %s: %w", rep.Branch, err)
	}
	if !strings.HasPrefix(head, rep.SHA) {
		return []string{fmt.Sprintf("branch %s is at %s, not at the %s you report", rep.Branch, shortSHA(head), rep.SHA)}, nil, nil
	}
	from, err := commit("refs/remotes/origin/"+base, "refs/heads/"+base)
	if err != nil {
		return nil, nil, fmt.Errorf("base %s: %w", base, err)
	}
	return f.owed(ctx, now, later, change{git: git, base: from, head: head, task: t.ID, project: project, report: rep})
}

// mergeRules says why a merge's change does not hold what the rules ask, "" when it does. What cannot be checked
// does not pass.
func (f *Fleet) mergeRules(ctx context.Context, m *ledger.Merge) string {
	if len(f.cfg.Skills.Library) == 0 {
		return ""
	}
	bad, err := func() ([]string, error) {
		set, err := f.ruleSet()
		if err != nil {
			return nil, err
		}
		kind, _, err := f.db.TaskKind(m.Task)
		if err != nil {
			return nil, err
		}
		now, later := set.For(m.Repo, kind)
		if len(now.Checks()) == 0 && len(later.Checks()) == 0 {
			return nil, nil
		}
		gctx, cancel := context.WithTimeout(ctx, gitTimeout)
		defer cancel()
		dir, base, err := f.fetchBase(gctx, m.Repo, m.Base)
		if err != nil {
			return nil, err
		}
		git := func(ctx context.Context, args ...string) (string, error) { return f.git(ctx, dir, args...) }
		c := change{git: git, base: base, head: m.Head, task: m.Task, project: m.Project}
		rs, err := f.db.TaskReports(m.Task, 0)
		if err != nil {
			return nil, err
		}
		for _, r := range slices.Backward(rs) { // its last report on this very commit
			if rep := check.ReadReport(agentText(r.Text)); rep.SHA != "" && strings.HasPrefix(m.Head, rep.SHA) {
				c.report = rep
				break
			}
		}
		bad, _, err := f.owed(gctx, now, later, c)
		return bad, err
	}()
	if err != nil {
		return "the fleet's rules could not be checked: " + err.Error()
	}
	if len(bad) == 0 {
		return ""
	}
	return "the change does not hold what the fleet's rules ask:\n- " + strings.Join(bad, "\n- ")
}

var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// cleanCommitScript prints the commit of the worktree $1 is at the top of, when nothing in it is uncommitted:
// from below its top the same command would do less.
const cleanCommitScript = `cd "$1" && p=$(git rev-parse --show-prefix) && [ -z "$p" ] && s=$(git status --porcelain) && [ -z "$s" ] && git rev-parse --verify 'HEAD^{commit}'`

// cleanCommit is the commit an agent's job is about to ship, "" when its worktree holds anything else or cannot say.
func (f *Fleet) cleanCommit(ctx context.Context, j ledger.Job) string {
	if j.Agent == fleetdAgent || len(f.cfg.Skills.Library) == 0 {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, reportCheckTimeout)
	defer cancel()
	var out strings.Builder
	if res, err := f.box(j.Agent).Rsh(cctx, []string{"sh", "-c", cleanCommitScript, "sh", j.Dir}, nil, &out); err != nil || res.Exit != 0 {
		return ""
	}
	if sha := strings.TrimSpace(out.String()); commitID.MatchString(sha) {
		return sha
	}
	return ""
}
