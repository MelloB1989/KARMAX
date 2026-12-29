package ledger

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// projectsSchema: big projects. The plan lives in the project's repo (plan.yaml); these rows are fleetd's import of it plus live state.
const projectsSchema = `
CREATE TABLE IF NOT EXISTS projects (
  id TEXT PRIMARY KEY, repo TEXT NOT NULL, plan_path TEXT NOT NULL, base TEXT NOT NULL,
  lead TEXT, state TEXT NOT NULL, plan_commit TEXT, settings TEXT,
  created INTEGER NOT NULL, updated INTEGER NOT NULL, close_at INTEGER, closed_at INTEGER,
  lead_session TEXT, outcome TEXT, close_reason TEXT);
CREATE TABLE IF NOT EXISTS milestones (
  project TEXT NOT NULL, id TEXT NOT NULL, ord INTEGER NOT NULL, title TEXT NOT NULL,
  goal TEXT, contract TEXT, state TEXT NOT NULL, updated INTEGER NOT NULL,
  PRIMARY KEY (project, id));
CREATE TABLE IF NOT EXISTS plan_tasks (
  project TEXT NOT NULL, id TEXT NOT NULL, milestone TEXT NOT NULL, ord INTEGER NOT NULL,
  title TEXT NOT NULL, brief TEXT, repo TEXT, compute TEXT, state TEXT NOT NULL,
  task TEXT, session TEXT, handoff TEXT, note TEXT, skills TEXT, updated INTEGER NOT NULL, tries INTEGER,
  PRIMARY KEY (project, id));
CREATE INDEX IF NOT EXISTS plan_tasks_task ON plan_tasks(task);
CREATE TABLE IF NOT EXISTS task_links (
  id INTEGER PRIMARY KEY AUTOINCREMENT, project TEXT NOT NULL, src TEXT NOT NULL, dst TEXT NOT NULL,
  kind TEXT NOT NULL, reason TEXT, by TEXT, at INTEGER NOT NULL, resolved INTEGER,
  UNIQUE (project, src, dst, kind));
CREATE TABLE IF NOT EXISTS project_told (
  project TEXT NOT NULL, key TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (project, key));
`

// Project states.
const (
	ProjectActive   = "active"
	ProjectPaused   = "paused"
	ProjectArchived = "archived"
	ProjectClosed   = "closed" // done and closed; listed, read-only, its lead's conversation kept
	// fleetd writes neither of these: a tool that ended projects in the database did. A close with an outcome takes them.
	ProjectDone      = "done"
	ProjectCancelled = "cancelled"
)

// Milestone states.
const (
	MilestonePlanned   = "planned"
	MilestoneActive    = "active"
	MilestoneDone      = "done"
	MilestoneCancelled = "cancelled"
)

// Plan task states, in the order work moves through them.
const (
	PlanPlanned   = "planned"   // waiting on depends_on
	PlanReady     = "ready"     // every dependency merged; may be dispatched
	PlanWorking   = "working"   // a fleet task is on it
	PlanBlocked   = "blocked"   // its agent waits in place on a blocked_on link
	PlanParked    = "parked"    // its agent left a handoff and freed its slot
	PlanReview    = "review"    // reported; an agent reviewer is reading it
	PlanQueued    = "queued"    // in the merge queue
	PlanMerged    = "merged"    // on the project's base branch
	PlanCancelled = "cancelled" // dropped from the plan
)

// Link kinds: depends_on comes from plan.yaml; blocked_on is found mid-task.
const (
	LinkDependsOn = "depends_on"
	LinkBlockedOn = "blocked_on"
)

// ErrNoProject is a project the ledger does not have; ErrNoPlanTask a plan task.
var (
	ErrNoProject  = errors.New("no such project")
	ErrNoPlanTask = errors.New("no such plan task")
)

// Project is one big project.
type Project struct {
	ID         string    `json:"id"`
	Repo       string    `json:"repo"`
	PlanPath   string    `json:"plan_path"`
	Base       string    `json:"base"`
	Lead       string    `json:"lead,omitempty"` // the lead's desk session
	State      string    `json:"state"`
	PlanCommit string    `json:"plan_commit,omitempty"` // the base commit the plan was imported from
	Settings   string    `json:"settings,omitempty"`    // plan.yaml's project settings, as JSON
	Created    time.Time `json:"created"`
	Updated    time.Time `json:"updated"`
	CloseAt    time.Time `json:"close_at,omitzero"`  // when fleetd closes this done project; PutProject never writes it
	ClosedAt   time.Time `json:"closed_at,omitzero"` // when it was closed; PutProject never writes it
	// LeadSession is the lead's Claude Code session as last seen on its desk; only SetLeadSession writes it.
	LeadSession string `json:"lead_session,omitempty"`
	// Outcome and CloseReason are how the operator closed it (OutcomeShipped, OutcomeDropped); only a close writes them.
	Outcome     string `json:"outcome,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
}

// Milestone groups tasks that share one goal and ship together.
type Milestone struct {
	Project  string    `json:"project"`
	ID       string    `json:"id"`
	Ord      int       `json:"ord"`
	Title    string    `json:"title"`
	Goal     string    `json:"goal,omitempty"`
	Contract string    `json:"contract,omitempty"` // a path in the repo both sides build against
	State    string    `json:"state"`
	Updated  time.Time `json:"updated"`
}

// PlanTask is one task of a plan; Task is the fleet task working it now, if any.
type PlanTask struct {
	Project   string   `json:"project"`
	ID        string   `json:"id"`
	Milestone string   `json:"milestone"`
	Ord       int      `json:"ord"`
	Title     string   `json:"title"`
	Brief     string   `json:"brief,omitempty"`
	Repo      string   `json:"repo,omitempty"`
	Compute   string   `json:"compute,omitempty"` // JSON: the compute its jobs ask for by default
	State     string   `json:"state"`
	Task      string   `json:"task,omitempty"`
	Session   string   `json:"session,omitempty"` // the parked session to resume
	Handoff   string   `json:"handoff,omitempty"`
	Note      string   `json:"note,omitempty"`
	Skills    []string `json:"skills,omitempty"` // from the project's skills library, besides fleet
	Kind      string   `json:"kind,omitempty"`   // what the fleet's rules know the work as
	Branch    string   `json:"branch,omitempty"` // the existing branch its work goes on with
	Tries     int      `json:"tries,omitempty"`  // runs that ended without a report since the last one that did
	// Undelivered counts the runs in a row whose brief or skills did not get to an agent; none is tried before RetryAt.
	Undelivered int       `json:"undelivered,omitempty"`
	RetryAt     time.Time `json:"retry_at,omitzero"`
	Updated     time.Time `json:"updated"`
}

// TaskLink is src waiting on dst, both plan task ids of one project.
type TaskLink struct {
	ID       int64     `json:"id"`
	Project  string    `json:"project"`
	Src      string    `json:"src"`
	Dst      string    `json:"dst"`
	Kind     string    `json:"kind"`
	Reason   string    `json:"reason,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at"`
	Resolved time.Time `json:"resolved,omitzero"`
}

// PutProject adds a project or changes its repo, plan path, base, lead and state.
func (db *DB) PutProject(p Project) error { return putProject(db.sql, p) }

func putProject(on interface {
	Exec(string, ...any) (sql.Result, error)
}, p Project) error {
	if p.State == "" {
		p.State = ProjectActive
	}
	_, err := on.Exec(`INSERT INTO projects(id, repo, plan_path, base, lead, state, plan_commit, settings, created, updated)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET repo=excluded.repo, plan_path=excluded.plan_path, base=excluded.base,
		lead=excluded.lead, state=excluded.state, plan_commit=COALESCE(excluded.plan_commit, projects.plan_commit),
		settings=COALESCE(excluded.settings, projects.settings), updated=excluded.updated`,
		p.ID, p.Repo, p.PlanPath, p.Base, nullStr(p.Lead), p.State, nullStr(p.PlanCommit), nullStr(p.Settings),
		p.Created.Unix(), p.Updated.Unix())
	return err
}

const projectCols = `id, repo, plan_path, base, COALESCE(lead,''), state, COALESCE(plan_commit,''), COALESCE(settings,''), created, updated, close_at, closed_at,
	COALESCE(lead_session,''), COALESCE(outcome,''), COALESCE(close_reason,'')`

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var created, updated int64
	var closeAt, closedAt sql.NullInt64
	err := row.Scan(&p.ID, &p.Repo, &p.PlanPath, &p.Base, &p.Lead, &p.State, &p.PlanCommit, &p.Settings, &created, &updated, &closeAt, &closedAt,
		&p.LeadSession, &p.Outcome, &p.CloseReason)
	p.Created, p.Updated = time.Unix(created, 0), time.Unix(updated, 0)
	p.CloseAt, p.ClosedAt = fromUnix(closeAt), fromUnix(closedAt)
	return p, err
}

// Project reads one project.
func (db *DB) Project(id string) (*Project, error) {
	p, err := scanProject(db.sql.QueryRow(`SELECT `+projectCols+` FROM projects WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoProject
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// Projects lists projects by id; archived ones only with all.
func (db *DB) Projects(all bool) ([]Project, error) {
	q := `SELECT ` + projectCols + ` FROM projects`
	if !all {
		q += ` WHERE state<>'` + ProjectArchived + `'`
	}
	rows, err := db.sql.Query(q + ` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Plan is one import of plan.yaml.
type Plan struct {
	Commit     string
	Settings   string
	Milestones []Milestone
	Tasks      []PlanTask
	Depends    []TaskLink // depends_on links; Kind is set here
}

// ImportPlan replaces a project's plan with an imported one, in one transaction.
// Live state (State, Task, Session, Handoff) of a task still in the plan is kept; one gone from it is cancelled.
func (db *DB) ImportPlan(project string, p Plan, now time.Time) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE projects SET plan_commit=?, settings=?, updated=? WHERE id=?`, nullStr(p.Commit), nullStr(p.Settings), now.Unix(), project)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoProject
	}
	if _, err := tx.Exec(`DELETE FROM milestones WHERE project=? AND id NOT IN (`+placeholders(len(p.Milestones))+`)`,
		append([]any{project}, idsOf(p.Milestones, func(m Milestone) string { return m.ID })...)...); err != nil {
		return err
	}
	for _, m := range p.Milestones {
		if m.State == "" {
			m.State = MilestonePlanned
		}
		if _, err := tx.Exec(`INSERT INTO milestones(project, id, ord, title, goal, contract, state, updated) VALUES(?,?,?,?,?,?,?,?)
			ON CONFLICT(project, id) DO UPDATE SET ord=excluded.ord, title=excluded.title, goal=excluded.goal,
			contract=excluded.contract, updated=excluded.updated`,
			project, m.ID, m.Ord, m.Title, nullStr(m.Goal), nullStr(m.Contract), m.State, now.Unix()); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE plan_tasks SET state=?, updated=? WHERE project=? AND state NOT IN (?,?) AND id NOT IN (`+placeholders(len(p.Tasks))+`)`,
		append([]any{PlanCancelled, now.Unix(), project, PlanMerged, PlanCancelled}, idsOf(p.Tasks, func(t PlanTask) string { return t.ID })...)...); err != nil {
		return err
	}
	// A task dropped and added again starts clean: no run, session, handoff, note or tries of its last life.
	if _, err := tx.Exec(`UPDATE plan_tasks SET task=NULL, session=NULL, handoff=NULL, note=NULL, tries=NULL, undelivered=NULL, retry_at=NULL WHERE project=? AND state=? AND id IN (`+placeholders(len(p.Tasks))+`)`,
		append([]any{project, PlanCancelled}, idsOf(p.Tasks, func(t PlanTask) string { return t.ID })...)...); err != nil {
		return err
	}
	for _, t := range p.Tasks {
		if t.State == "" {
			t.State = PlanPlanned
		}
		if _, err := tx.Exec(`INSERT INTO plan_tasks(project, id, milestone, ord, title, brief, repo, compute, skills, kind, branch, state, updated) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(project, id) DO UPDATE SET milestone=excluded.milestone, ord=excluded.ord, title=excluded.title,
			brief=excluded.brief, repo=excluded.repo, compute=excluded.compute, skills=excluded.skills, kind=excluded.kind, branch=excluded.branch,
			state=CASE WHEN plan_tasks.state=? THEN ? ELSE plan_tasks.state END, updated=excluded.updated`,
			project, t.ID, t.Milestone, t.Ord, t.Title, nullStr(t.Brief), nullStr(t.Repo), nullStr(t.Compute), nullStr(strings.Join(t.Skills, ",")), nullStr(t.Kind), nullStr(t.Branch), t.State, now.Unix(),
			PlanCancelled, PlanPlanned); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`DELETE FROM task_links WHERE project=? AND kind=?`, project, LinkDependsOn); err != nil {
		return err
	}
	for _, l := range p.Depends {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO task_links(project, src, dst, kind, reason, by, at) VALUES(?,?,?,?,?,?,?)`,
			project, l.Src, l.Dst, LinkDependsOn, nullStr(l.Reason), "plan", now.Unix()); err != nil {
			return err
		}
	}
	// A ready task nobody took that gained a dependency waits for it again.
	if _, err := tx.Exec(`UPDATE plan_tasks SET state=?, updated=? WHERE project=? AND state=? AND task IS NULL
		AND id IN (SELECT src FROM task_links WHERE project=? AND kind=? AND resolved IS NULL)`,
		PlanPlanned, now.Unix(), project, PlanReady, project, LinkDependsOn); err != nil {
		return err
	}
	return tx.Commit()
}

func placeholders(n int) string {
	if n == 0 {
		return "NULL"
	}
	return "?" + strings.Repeat(",?", n-1)
}

func idsOf[T any](xs []T, id func(T) string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = id(x)
	}
	return out
}

// Milestones lists a project's milestones in plan order.
func (db *DB) Milestones(project string) ([]Milestone, error) {
	rows, err := db.sql.Query(`SELECT project, id, ord, title, COALESCE(goal,''), COALESCE(contract,''), state, updated
		FROM milestones WHERE project=? ORDER BY ord, id`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Milestone
	for rows.Next() {
		var m Milestone
		var up int64
		if err := rows.Scan(&m.Project, &m.ID, &m.Ord, &m.Title, &m.Goal, &m.Contract, &m.State, &up); err != nil {
			return nil, err
		}
		m.Updated = time.Unix(up, 0)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMilestoneState moves a milestone.
func (db *DB) SetMilestoneState(project, id, state string, now time.Time) error {
	_, err := db.sql.Exec(`UPDATE milestones SET state=?, updated=? WHERE project=? AND id=?`, state, now.Unix(), project, id)
	return err
}

const planTaskCols = `project, id, milestone, ord, title, COALESCE(brief,''), COALESCE(repo,''), COALESCE(compute,''), state,
	COALESCE(task,''), COALESCE(session,''), COALESCE(handoff,''), COALESCE(note,''), COALESCE(skills,''), COALESCE(kind,''), COALESCE(branch,''), COALESCE(tries,0), COALESCE(undelivered,0), retry_at, updated`

func scanPlanTask(row interface{ Scan(...any) error }) (PlanTask, error) {
	var t PlanTask
	var up int64
	var retry sql.NullInt64
	var skills string
	err := row.Scan(&t.Project, &t.ID, &t.Milestone, &t.Ord, &t.Title, &t.Brief, &t.Repo, &t.Compute, &t.State,
		&t.Task, &t.Session, &t.Handoff, &t.Note, &skills, &t.Kind, &t.Branch, &t.Tries, &t.Undelivered, &retry, &up)
	t.Updated, t.RetryAt = time.Unix(up, 0), fromUnix(retry)
	if skills != "" {
		t.Skills = strings.Split(skills, ",")
	}
	return t, err
}

// PlanTasks lists a project's tasks in plan order; milestone "" is every milestone.
func (db *DB) PlanTasks(project, milestone string) ([]PlanTask, error) {
	rows, err := db.sql.Query(`SELECT `+planTaskCols+` FROM plan_tasks WHERE project=? AND (?='' OR milestone=?)
		ORDER BY (SELECT ord FROM milestones m WHERE m.project=plan_tasks.project AND m.id=plan_tasks.milestone), ord, id`,
		project, milestone, milestone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanTask
	for rows.Next() {
		t, err := scanPlanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// PlanTaskOf is the plan task a fleet task works, if any.
func (db *DB) PlanTaskOf(task string) (*PlanTask, error) {
	t, err := scanPlanTask(db.sql.QueryRow(`SELECT `+planTaskCols+` FROM plan_tasks WHERE task=?`, task))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// PlanTaskUpdate changes a plan task's live state; a nil field is left as it is.
type PlanTaskUpdate struct {
	State, Task, Session, Handoff, Note *string
	Tries, Undelivered                  *int
	RetryAt                             *time.Time
}

// UpdatePlanTask applies u to one plan task.
func (db *DB) UpdatePlanTask(project, id string, u PlanTaskUpdate, now time.Time) error {
	n, err := db.updatePlanTask(project, id, u, nil, now)
	if err == nil && n == 0 {
		return ErrNoPlanTask
	}
	return err
}

// PlanTaskWas is what a plan task must still be for a conditional update: its state, and the fleet task it names ("" for none).
type PlanTaskWas struct{ State, Task string }

// UpdatePlanTaskIf applies u only if the plan task is still as was says; false when it moved meanwhile.
func (db *DB) UpdatePlanTaskIf(project, id string, was PlanTaskWas, u PlanTaskUpdate, now time.Time) (bool, error) {
	n, err := db.updatePlanTask(project, id, u, &was, now)
	return n == 1, err
}

func (db *DB) updatePlanTask(project, id string, u PlanTaskUpdate, was *PlanTaskWas, now time.Time) (int64, error) {
	sets, args := []string{"updated=?"}, []any{now.Unix()}
	for _, f := range []struct {
		col string
		v   *string
	}{{"state", u.State}, {"task", u.Task}, {"session", u.Session}, {"handoff", u.Handoff}, {"note", u.Note}} {
		if f.v != nil {
			sets = append(sets, f.col+"=?")
			args = append(args, nullStr(*f.v))
		}
	}
	if u.Tries != nil {
		sets = append(sets, "tries=?")
		args = append(args, nullInt(int64(*u.Tries)))
	}
	if u.Undelivered != nil {
		sets = append(sets, "undelivered=?")
		args = append(args, nullInt(int64(*u.Undelivered)))
	}
	if u.RetryAt != nil {
		sets = append(sets, "retry_at=?")
		args = append(args, unix(*u.RetryAt))
	}
	q := `UPDATE plan_tasks SET ` + strings.Join(sets, ", ") + ` WHERE project=? AND id=?`
	args = append(args, project, id)
	if was != nil {
		q += ` AND state=? AND COALESCE(task,'')=?`
		args = append(args, was.State, was.Task)
	}
	res, err := db.sql.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Told records that a project's lead was told of key; false when it had been already.
func (db *DB) Told(project, key string, now time.Time) (bool, error) {
	res, err := db.sql.Exec(`INSERT OR IGNORE INTO project_told(project, key, at) VALUES(?,?,?)`, project, key, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ToldAt is when Told recorded a key; zero when it did not.
func (db *DB) ToldAt(project, key string) (time.Time, error) {
	var at sql.NullInt64
	err := db.sql.QueryRow(`SELECT max(at) FROM project_told WHERE project=? AND key=?`, project, key).Scan(&at)
	return fromUnix(at), err
}

// ForgetTold drops a project's told keys with a prefix except those kept, so what comes back is told again.
func (db *DB) ForgetTold(project, prefix string, keep []string) error {
	q, args := `DELETE FROM project_told WHERE project=? AND substr(key, 1, ?)=?`, []any{project, len(prefix), prefix}
	if len(keep) > 0 {
		q += ` AND key NOT IN (` + placeholders(len(keep)) + `)`
		args = append(args, idsOf(keep, func(k string) string { return k })...)
	}
	_, err := db.sql.Exec(q, args...)
	return err
}

// ResolveLink marks one link resolved.
func (db *DB) ResolveLink(id int64, now time.Time) error {
	_, err := db.sql.Exec(`UPDATE task_links SET resolved=? WHERE id=? AND resolved IS NULL`, now.Unix(), id)
	return err
}

// ResolveLinksFrom marks resolved every open link of a kind from src: what it waited on no longer matters.
func (db *DB) ResolveLinksFrom(project, src, kind string, now time.Time) error {
	_, err := db.sql.Exec(`UPDATE task_links SET resolved=? WHERE project=? AND src=? AND kind=? AND resolved IS NULL`, now.Unix(), project, src, kind)
	return err
}

// AddLink records that src waits on dst and returns its id; the same open link twice is one.
func (db *DB) AddLink(l TaskLink) (int64, error) {
	_, err := db.sql.Exec(`INSERT INTO task_links(project, src, dst, kind, reason, by, at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(project, src, dst, kind) DO UPDATE SET reason=excluded.reason, by=excluded.by, resolved=NULL`,
		l.Project, l.Src, l.Dst, l.Kind, nullStr(l.Reason), nullStr(l.By), l.At.Unix())
	if err != nil {
		return 0, err
	}
	var id int64
	err = db.sql.QueryRow(`SELECT id FROM task_links WHERE project=? AND src=? AND dst=? AND kind=?`, l.Project, l.Src, l.Dst, l.Kind).Scan(&id)
	return id, err
}

// ResolveLinks marks every open link to dst resolved (dst merged) and returns them.
func (db *DB) ResolveLinks(project, dst string, now time.Time) ([]TaskLink, error) {
	open, err := db.Links(project, true)
	if err != nil {
		return nil, err
	}
	var out []TaskLink
	for _, l := range open {
		if l.Dst != dst {
			continue
		}
		if _, err := db.sql.Exec(`UPDATE task_links SET resolved=? WHERE id=?`, now.Unix(), l.ID); err != nil {
			return out, err
		}
		l.Resolved = now
		out = append(out, l)
	}
	return out, nil
}

// Links lists a project's links; openOnly keeps those not resolved.
func (db *DB) Links(project string, openOnly bool) ([]TaskLink, error) {
	q := `SELECT id, project, src, dst, kind, COALESCE(reason,''), COALESCE(by,''), at, resolved FROM task_links WHERE project=?`
	if openOnly {
		q += ` AND resolved IS NULL`
	}
	rows, err := db.sql.Query(q+` ORDER BY id`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskLink
	for rows.Next() {
		var l TaskLink
		var at int64
		var res sql.NullInt64
		if err := rows.Scan(&l.ID, &l.Project, &l.Src, &l.Dst, &l.Kind, &l.Reason, &l.By, &at, &res); err != nil {
			return nil, err
		}
		l.At, l.Resolved = time.Unix(at, 0), fromUnix(res)
		out = append(out, l)
	}
	return out, rows.Err()
}

// SetTaskPlan files a fleet task under a project's plan task.
func (db *DB) SetTaskPlan(task, project, milestone, item string) error {
	_, err := db.sql.Exec(`UPDATE tasks SET project=?, milestone=?, item=? WHERE id=?`, nullStr(project), nullStr(milestone), nullStr(item), task)
	return err
}

// TaskItem is the plan task a fleet task was filed under, "" for none.
func (db *DB) TaskItem(task string) (string, error) {
	var item string
	err := db.sql.QueryRow(`SELECT COALESCE(item,'') FROM tasks WHERE id=?`, task).Scan(&item)
	return item, err
}

// TakeTask gives a plan task that is still as t says a fleet task of its project as its own, with its merges, in the
// state given; its tries start over. False when the plan task moved meanwhile, or another one has the fleet task.
func (db *DB) TakeTask(t PlanTask, task, state, note string, now time.Time) (bool, error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE plan_tasks SET state=?, task=?, note=?, session=NULL, tries=0, undelivered=0, retry_at=NULL, updated=?
		WHERE project=? AND id=? AND state=? AND COALESCE(task,'')=? AND NOT EXISTS (SELECT 1 FROM plan_tasks WHERE task=?)`,
		state, task, note, now.Unix(), t.Project, t.ID, t.State, t.Task, task)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE tasks SET milestone=?, item=? WHERE id=?`, nullStr(t.Milestone), t.ID, task); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE merges SET item=? WHERE project=? AND task=? AND COALESCE(item,'')=''`, t.ID, t.Project, task); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// OpenTasksOfPlan is the ids of a plan task's fleet tasks still open, oldest first.
func (db *DB) OpenTasksOfPlan(project, item string) ([]string, error) {
	rows, err := db.sql.Query(`SELECT id FROM tasks WHERE project=? AND item=? AND closed IS NULL ORDER BY assigned, id`, project, item)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SetTaskSkills records the skills a fleet task's agent was given, besides fleet, which every agent keeps.
func (db *DB) SetTaskSkills(task string, skills []string) error {
	_, err := db.sql.Exec(`UPDATE tasks SET skills=? WHERE id=?`, nullStr(strings.Join(skills, ",")), task)
	return err
}

// TaskSkills is the skills a fleet task's agent was given.
func (db *DB) TaskSkills(task string) ([]string, error) {
	var s string
	err := db.sql.QueryRow(`SELECT COALESCE(skills,'') FROM tasks WHERE id=?`, task).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) || s == "" {
		return nil, nil
	}
	return strings.Split(s, ","), err
}

// SetTaskKind marks a task as one the fleet's rules apply to, of a kind; "" is none in particular.
func (db *DB) SetTaskKind(task, kind string) error {
	_, err := db.sql.Exec(`UPDATE tasks SET kind=? WHERE id=?`, kind, task)
	return err
}

// ClearTaskKind says the fleet's rules do not apply to a task.
func (db *DB) ClearTaskKind(task string) error {
	_, err := db.sql.Exec(`UPDATE tasks SET kind=NULL WHERE id=?`, task)
	return err
}

// TaskKind is a task's kind, and whether the fleet's rules apply to it.
func (db *DB) TaskKind(task string) (kind string, ruled bool, err error) {
	var k sql.NullString
	err = db.sql.QueryRow(`SELECT kind FROM tasks WHERE id=?`, task).Scan(&k)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return k.String, k.Valid, err
}

// SessionArchive is the archive a session ended in, "" if it has none.
func (db *DB) SessionArchive(sid string) (string, error) {
	var id string
	err := db.sql.QueryRow(`SELECT COALESCE(archive_id,'') FROM sessions WHERE id=?`, sid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
