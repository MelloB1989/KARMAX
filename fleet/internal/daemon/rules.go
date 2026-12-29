package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/check"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/rules"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// rulingState counts the reports sent back, by task, and keeps the last rules that could be read.
type rulingState struct {
	mu   sync.Mutex
	back map[string]int

	setMu sync.Mutex
	good  rules.Set
	told  string // the trouble with the rules files that was last told
}

// errRules is what every trouble with the rules files wraps.
var errRules = errors.New("the fleet's rules")

// maxSentBack is how often a task's report is sent back. The next one goes through with what it lacks noted on it: a
// report is never lost to a check its agent cannot meet, and the merge gate checks the change again.
const maxSentBack = 3

// reportCheckTimeout bounds the checks of one report, whose agent waits for the answer.
const reportCheckTimeout = 30 * time.Second

// ruleSet is the fleet's rules, read as they are now. When they cannot be read, the last good ones stay in force; with
// none since fleetd started it is an error. Either way you are told, once for each trouble.
func (f *Fleet) ruleSet() (rules.Set, error) {
	r := &f.ruling
	r.setMu.Lock()
	defer r.setMu.Unlock()
	s, err := rules.Load(f.cfg.Skills.LibraryDirs(f.cfg.Home))
	trouble := ""
	switch {
	case err != nil && r.good != nil:
		trouble = fmt.Sprintf("the fleet's rules cannot be read, the last good ones stay in force until fleetd restarts: %v", err)
	case err != nil:
		trouble = fmt.Sprintf("the fleet's rules cannot be read, so no ruled task starts and no merge passes: %v", err)
	default:
		r.good = s
		if w := s.Warnings(); len(w) > 0 {
			trouble = "the fleet's rules: " + strings.Join(w, "; ")
		}
	}
	if trouble != "" && trouble != r.told {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		f.alert(ctx, fleetdAgent, trouble)
		cancel()
	}
	r.told = trouble
	if err != nil && r.good == nil {
		return nil, fmt.Errorf("%w: %w", errRules, err)
	}
	return r.good, nil
}

// noRule says, for people, that a task of a kind in a repo is not checked by rule, or perhaps not by all it should be.
func (f *Fleet) noRule(repo, kind string) string {
	if len(f.cfg.Skills.Library) == 0 {
		return ""
	}
	set, err := f.ruleSet()
	if err != nil {
		return ""
	}
	return set.Missed(repo, kind)
}

// unstartable tells the lead once of a plan task that cannot start until somebody changes its skills, its kind or the
// rules, and notes it on the task; false when err is of another sort. It is tried again each tick.
func (f *Fleet) unstartable(ctx context.Context, p ledger.Project, t *ledger.PlanTask, err error, now time.Time) bool {
	if !errors.Is(err, ErrBadInput) && !errors.Is(err, errRules) {
		return false
	}
	note := cannotStartNote + oneLine(err.Error())
	if t.Note != note {
		f.casPlan(t, ledger.PlanTaskUpdate{Note: &note}, now)
	}
	f.tellLeadOnce(ctx, p, unstartableKey(t.ID)+note, fmt.Sprintf("plan task %s cannot start: %s. fleetd tries again by itself once that is put right.", t.ID, oneLine(err.Error())), now)
	return true
}

const cannotStartNote = "cannot start: "

func unstartableKey(item string) string { return "unstartable:" + item + ":" }

// startedByRule clears what unstartable noted, and tells the lead when no rule looks at the plan task that started.
func (f *Fleet) startedByRule(ctx context.Context, p ledger.Project, t *ledger.PlanTask, now time.Time) {
	if strings.HasPrefix(t.Note, cannotStartNote) {
		f.casPlan(t, ledger.PlanTaskUpdate{Note: ptr("")}, now)
		if err := f.db.ForgetTold(p.ID, unstartableKey(t.ID), nil); err != nil {
			f.Log("ledger: told %s: %v", p.ID, err)
		}
	}
	if why := f.noRule(firstNonEmpty(t.Repo, p.Repo), t.Kind); why != "" {
		f.tellLeadOnce(ctx, p, "norule:"+t.ID+":"+why, fmt.Sprintf("plan task %s started, but %s: what no rule covers is not checked by rule.", t.ID, why), now)
	}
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
	names = slices.Clone(names)
	for _, n := range slices.Concat(now, later).Skills() {
		names = append(names, fromLibrary+n) // taskSkills takes each once
	}
	return names, nil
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

// verdict is what the rules say of a change.
type verdict struct {
	bad       []string     // what it lacks
	unchecked []string     // the rules it holds by a job whose command nobody named
	held      []string     // files a job that its report names did not get
	unsure    []ledger.Job // jobs that would prove it, had their files been compared with the commit
	checked   bool         // whether any check applied to it
}

// note is what a verdict leaves open, for people; missed is what Missed says of its task.
func (v verdict) note(missed string) string {
	var out []string
	if !v.checked {
		out = append(out, "no rule applies: nothing was checked")
	}
	if missed != "" {
		out = append(out, missed)
	}
	if len(v.unchecked) > 0 {
		out = append(out, "command not checked: a job ended 0, but no command that counts is named by rule "+strings.Join(v.unchecked, ", "))
	}
	for _, j := range v.unsure {
		out = append(out, "job "+j.ID+" ended 0, but "+notCompared(j)+": it proves nothing yet")
	}
	if len(v.held) > 0 {
		out = append(out, "the job ran without files held back for their names: "+strings.Join(v.held, ", "))
	}
	return strings.Join(out, "; ")
}

// owed is what the rules of a change's repo, its kind and the paths it touched say of it.
func (f *Fleet) owed(ctx context.Context, now, later rules.Set, c change) (verdict, error) {
	var out, unchecked, held []string
	var unsure []ledger.Job
	files, err := check.Changed(ctx, c.git, c.base, c.head)
	if err != nil {
		return verdict{}, err
	}
	touched := later.Touched(check.Paths(files), globMatch)
	in := slices.Concat(now, touched)
	for _, k := range in.Checks() {
		var bad []string
		var again []ledger.Job
		switch k {
		case rules.CheckTests:
			bad, err = check.Tests(ctx, c.git, c.base, c.head, files)
		case rules.CheckReport:
			bad = c.report.Missing()
		case rules.CheckJob:
			bad, again, err = f.jobProof(c, in.Requiring(k))
		case rules.CheckBrowser:
			bad, again, err = f.browserProof(c, in.Requiring(k))
		default:
			err = fmt.Errorf("no check %q", k)
		}
		if err != nil {
			return verdict{}, fmt.Errorf("check %s: %w", k, err)
		}
		for _, b := range bad {
			out = append(out, k+": "+b)
		}
		for _, j := range again {
			if !slices.ContainsFunc(unsure, func(o ledger.Job) bool { return o.ID == j.ID }) {
				unsure = append(unsure, j)
			}
		}
	}
	for _, r := range in {
		if !r.NamesCommands() && (slices.Contains(r.Checks, rules.CheckJob) || slices.Contains(r.Checks, rules.CheckBrowser)) {
			unchecked = append(unchecked, r.Name)
		}
	}
	if ks := in.Checks(); slices.Contains(ks, rules.CheckJob) || slices.Contains(ks, rules.CheckBrowser) {
		done, _, err := f.doneJobs(c)
		if err != nil {
			return verdict{}, err
		}
		for _, j := range done {
			if slices.Contains(c.report.Jobs, j.ID) {
				held = append(held, j.Held...)
			}
		}
		slices.Sort(held)
		held = slices.Compact(held)
	}
	if s := touched.Skills(); len(out) > 0 && len(s) > 0 {
		out = append(out, "the change touches paths with skills of their own; read them (~/.claude/skills/<name>/SKILL.md): "+strings.Join(s, ", "))
	}
	return verdict{bad: out, unchecked: unchecked, held: held, unsure: unsure, checked: len(in.Checks()) > 0}, nil
}

// doneJobs are the jobs of the change's task (its project's, when it has one) that ended 0 on its head, newest first, and
// those that would be among them, had their files been compared. A merge's checks are not: they run after. What proveAgain
// ran again for an agent is.
func (f *Fleet) doneJobs(c change) (done, unsure []ledger.Job, _ error) {
	q := ledger.JobQuery{Task: c.task, States: []string{ledger.JobDone}, Newest: true, Limit: 2000}
	if c.project != "" {
		q.Task, q.Project = "", c.project // a plan task may have had several runs
	}
	js, err := f.db.Jobs(q)
	for _, j := range js {
		switch {
		case j.Agent == fleetdAgent && j.Kind == ledger.JobCheck:
		case noProof(j, c.head) == "":
			done = append(done, j)
		case j.Agent != fleetdAgent && (j.Commit == c.head || j.Commit == "") && notCompared(j) != "" && *j.ExitCode == 0 && heldTest(j) == "":
			unsure = append(unsure, j)
		}
	}
	return done, unsure, err
}

// notCompared says that a job's files could not be compared with the commit they were shipped from, "" when they were, or
// when the job ended without a result: what it says is then neither for the commit nor against it.
func notCompared(j ledger.Job) string {
	if j.ExitCode == nil || j.Clean != nil || j.Commit == "" && j.NotCompared == "" {
		return ""
	}
	why := "its files could not be compared with those of " + firstNonEmpty(shortSHA(j.Commit), "a commit")
	if j.NotCompared != "" {
		why += " (" + oneLine(j.NotCompared) + ")"
	}
	return why
}

func heldTest(j ledger.Job) string {
	if i := slices.IndexFunc(j.Held, check.IsTest); i >= 0 {
		return j.Held[i]
	}
	return ""
}

// withoutTest says without which test a job ran for its name, or that one may be among too many files to name; "" for none.
func withoutTest(j ledger.Job) string {
	if t := heldTest(j); t != "" {
		return "without the test " + t + ", which the host holds back for its name (compute.ship_deny): rename it"
	}
	if j.HeldCount > len(j.Held) {
		return fmt.Sprintf("without %d files held back for their names (compute.ship_deny), too many to name them all, so a test may be among them", j.HeldCount)
	}
	return ""
}

// noProof says why a job proves nothing of commit head, "" when it does: it ended 0, on exactly that commit's files as
// fleetd shipped and compared them (shippedFrom), with no test among those held back by name.
func noProof(j ledger.Job, head string) string {
	switch {
	case j.State != ledger.JobDone || j.ExitCode == nil || *j.ExitCode != 0:
		return "did not end 0 (" + j.State + ")"
	case j.Commit != "" && j.Commit != head:
		return "ran on " + shortSHA(j.Commit) + ", not on " + shortSHA(head)
	case j.NotCompared != "":
		return "proves nothing, by no fault of the change: " + notCompared(j)
	case j.Commit == "" || j.Clean == nil:
		return "ran on files fleetd could not compare with a commit: run it with fleetctl job run in your worktree, committed"
	case !*j.Clean:
		return "ran on files that are not those of " + shortSHA(head) + ", whatever git status says: commit or remove the others, undo skip-worktree and assume-unchanged, then run it again. If git status is empty, a file is not as a checkout writes it (mixed line ends, an old $Id$): delete it, git checkout -- FILE, commit if it then shows a change, and run the job again"
	}
	if why := withoutTest(j); why != "" {
		return "ran " + why
	}
	return ""
}

// jobProof says why no job proves the change: every job its report names must be one of doneJobs, it names one, and
// for each rule that names commands one of them ran such a command. again are the jobs it names that are to run again
// first, for their files were not compared.
func (f *Fleet) jobProof(c change, in rules.Set) (bad []string, again []ledger.Job, _ error) {
	done, unsure, err := f.doneJobs(c)
	if err != nil {
		return nil, nil, err
	}
	if len(c.report.Jobs) == 0 {
		return []string{fmt.Sprintf("the report's tests line names no job that ended 0 on %s", shortSHA(c.head))}, nil, nil
	}
	named := slices.DeleteFunc(slices.Clone(done), func(j ledger.Job) bool { return !slices.Contains(c.report.Jobs, j.ID) })
	for _, id := range c.report.Jobs {
		is := func(j ledger.Job) bool { return j.ID == id }
		if slices.ContainsFunc(named, is) {
			continue
		}
		if i := slices.IndexFunc(unsure, is); i >= 0 {
			named = append(named, unsure[i])
			if !slices.ContainsFunc(done, func(j ledger.Job) bool { return j.Agent == fleetdAgent && j.Cmd == unsure[i].Cmd }) {
				again = append(again, unsure[i])
			}
			continue
		}
		why := "is not a job of this task"
		if j, err := f.db.GetJob(id); err == nil && (j.Task == c.task || c.project != "" && j.Project == c.project) {
			why = cmp.Or(noProof(*j, c.head), "is fleetd's own")
		} else if err != nil && !errors.Is(err, ledger.ErrNoJob) {
			return nil, nil, err
		}
		bad = append(bad, "job "+id+" "+why)
	}
	for _, r := range in {
		if r.NamesCommands() && !slices.ContainsFunc(named, func(j ledger.Job) bool { return r.Counts(j.Cmd) }) {
			bad = append(bad, fmt.Sprintf("no job the report names ran a command that counts for rule %s on %s: run %s", r.Name, shortSHA(c.head), r.Counted()))
		}
	}
	return bad, again, nil
}

// maxBrowserFile is the most of a browser run's results that is read.
const maxBrowserFile = 32 << 20

// browserProof says why no browser run proves the change: for each rule, a job on its head whose command counts
// brought back results that count. again are jobs that would, once they have run again on files that were compared.
func (f *Fleet) browserProof(c change, in rules.Set) (bad []string, again []ledger.Job, _ error) {
	done, unsure, err := f.doneJobs(c)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range in {
		why, err := f.browserRun(c, r, done)
		if err != nil {
			return nil, nil, err
		}
		for i := 0; i < len(unsure) && why != ""; i++ {
			no, err := f.browserRun(c, r, unsure[i:i+1])
			if err != nil {
				return nil, nil, err
			}
			if no == "" {
				why, again = "", append(again, unsure[i])
			}
		}
		if why != "" && !slices.Contains(bad, why) {
			bad = append(bad, why)
		}
	}
	return bad, again, nil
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
	v, err := f.reportOwes(cctx, t, kind, rep)
	if err != nil {
		f.Log("task %s: its report was not checked: %v", task, err)
		return "\n[fleetd] This report was not checked against the fleet's rules: " + oneLine(err.Error()), nil
	}
	bad, note := v.bad, ""
	if rep.Branch != "" {
		if note = v.note(f.noRule(t.Repo, kind)); note != "" {
			note = "\n[fleetd] " + note
		}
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
func (f *Fleet) reportOwes(ctx context.Context, t *ledger.Task, kind string, rep check.Report) (verdict, error) {
	set, err := f.ruleSet()
	if err != nil {
		return verdict{}, err
	}
	now, later := set.For(t.Repo, kind)
	if rep.Branch == "" {
		if len(now.Checks()) == 0 {
			return verdict{}, nil // work that only read: no change, nothing owed
		}
		return verdict{bad: rep.Missing(), checked: true}, nil
	}
	if len(now.Checks()) == 0 && len(later.Checks()) == 0 {
		return verdict{}, nil
	}
	if t.Repo == "" {
		return verdict{}, errors.New("the task names no repo")
	}
	if err := safegit.CheckBranch(rep.Branch); err != nil {
		return verdict{}, err
	}
	project, err := f.db.TaskFiled(t.ID)
	if err != nil {
		return verdict{}, err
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
		return verdict{}, fmt.Errorf("branch %s: %w", rep.Branch, err)
	}
	if !strings.HasPrefix(head, rep.SHA) {
		return verdict{bad: []string{fmt.Sprintf("branch %s is at %s, not at the %s you report", rep.Branch, shortSHA(head), rep.SHA)}, checked: true}, nil
	}
	from, err := commit("refs/remotes/origin/"+base, "refs/heads/"+base)
	if err != nil {
		return verdict{}, fmt.Errorf("base %s: %w", base, err)
	}
	return f.owed(ctx, now, later, change{git: git, base: from, head: head, task: t.ID, project: project, report: rep})
}

// mergeRules is what the rules say of a merge's change. An error says that could not be told, which is no fault of the
// change.
func (f *Fleet) mergeRules(ctx context.Context, m *ledger.Merge, now time.Time) (v verdict, missed string, _ error) {
	set, err := f.ruleSet()
	if err != nil {
		return v, "", err
	}
	kind, _, err := f.db.TaskKind(m.Task)
	if err != nil {
		return v, "", err
	}
	missed = set.Missed(m.Repo, kind)
	rnow, later := set.For(m.Repo, kind)
	if len(rnow.Checks()) == 0 && len(later.Checks()) == 0 {
		return v, missed, nil
	}
	gctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	dir, base, err := f.fetchBase(gctx, m.Repo, m.Base)
	if err != nil {
		return v, missed, err
	}
	git := func(ctx context.Context, args ...string) (string, error) { return f.git(ctx, dir, args...) }
	c := change{git: git, base: base, head: m.Head, task: m.Task, project: m.Project}
	r, rep, err := f.headReport(m)
	if err != nil {
		return v, missed, err
	}
	c.report = rep
	if v, err = f.owed(gctx, rnow, later, c); err == nil && r != nil {
		_, err = f.db.Told(m.Project, reportKey(m, r), now) // reportedAgain looks for a later one
	}
	return v, missed, err
}

// headReport is the last report of a merge's task on the very commit its gates are for; nil is none.
func (f *Fleet) headReport(m *ledger.Merge) (*ledger.Relay, check.Report, error) {
	rs, err := f.db.TaskReports(m.Task, 0)
	if err != nil {
		return nil, check.Report{}, err
	}
	for i := range slices.Backward(rs) {
		if rep := check.ReadReport(agentText(rs[i].Text)); rep.SHA != "" && strings.HasPrefix(m.Head, rep.SHA) {
			return &rs[i], rep, nil
		}
	}
	return nil, check.Report{}, nil
}

func reportKey(m *ledger.Merge, r *ledger.Relay) string {
	return fmt.Sprintf("merge:%d:report:%d", m.ID, r.ID)
}

// reportedAgain says a merge that the rules hold has a report on the same commit that they have not seen: it may name
// the job that was missing.
func (f *Fleet) reportedAgain(m *ledger.Merge, now time.Time) bool {
	if m.CI != ledger.GateFailed || m.CIJob != "" || len(f.cfg.Skills.Library) == 0 {
		return false
	}
	r, _, err := f.headReport(m)
	if err != nil || r == nil {
		return false
	}
	first, err := f.db.Told(m.Project, reportKey(m, r), now)
	return err == nil && first
}
