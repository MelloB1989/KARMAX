package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// leadSkill is the lead's manual, the fleet-lead skill: fleetd installs it on its own machine, never in an agent's image.
//
//go:embed skills/fleet-lead/SKILL.md
var leadSkill []byte

// leadSkillName is the skill every lead is given, in its desk's ~/.claude/skills.
const leadSkillName = config.LeadSkill

// skillDesk is a desk that installs a Claude Code skill for its sessions, as user when one is given (*desk.Manager).
type skillDesk interface {
	InstallSkill(ctx context.Context, user, name string, body []byte) error
}

// trustDesk is a desk whose Claude Code asks whether a folder is trusted (*desk.Manager).
type trustDesk interface {
	Trust(ctx context.Context, user, dir string) error
}

// LeadDesk is the desk on fleetd's machine, where each project's lead runs; *desk.Manager is the real one.
type LeadDesk interface {
	Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error)
	List(ctx context.Context, lines int) (fleetapi.DeskList, error)
	Tell(ctx context.Context, name, from, text string) error
}

// SetLeadDesk gives fleetd the desk its project leads run on.
func (f *Fleet) SetLeadDesk(d LeadDesk) {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	f.proj.desk = d
}

func (f *Fleet) leadDesk() LeadDesk {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	return f.proj.desk
}

// SetAsksOfLead sets what says that somebody else asks people about a project whose lead was ended (exthost.Hosts).
func (f *Fleet) SetAsksOfLead(ask func(ctx context.Context, project string) (asks, notYet bool)) {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	f.proj.asksOfLead = ask
}

// leadName is the desk session a project's lead runs in.
func leadName(project string) string { return fleetapi.LeadPrefix + project }

// leadStart is how a lead starts: Resume is a Claude Code session to resume, Note a message sent after the brief.
type leadStart struct{ Resume, Note string }

// resumeID is a Claude Code session id a lead may be resumed in.
var resumeID = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// startLead starts a project's lead as a desk session in its repo and returns the session's name.
func (f *Fleet) startLead(ctx context.Context, p ledger.Project) (string, error) {
	return f.startLeadWith(ctx, p, leadStart{})
}

// startLeadWith is startLead, resuming a conversation and sending a note when how says so.
func (f *Fleet) startLeadWith(ctx context.Context, p ledger.Project, how leadStart) (string, error) {
	d := f.leadDesk()
	if d == nil {
		return "", errors.New("this fleetd has no desk to run the lead on (desk: is off)")
	}
	cmd := "claude"
	if m := f.cfg.Projects.LeadModel; m != "" {
		cmd += " --model " + m
	}
	if how.Resume != "" {
		if !resumeID.MatchString(how.Resume) {
			return "", fmt.Errorf("resume %q: no Claude Code session id", how.Resume)
		}
		cmd += " --resume " + how.Resume
	}
	file, err := f.leadToken(p.ID)
	if err != nil {
		return "", fmt.Errorf("the lead's token: %w", err)
	}
	// The lead's fleetctl reads its token from the file: its value is on no command line. FLEET_TOKEN and
	// FLEET_OPERATOR_TOKEN set empty are no fallback: never a token the desk's or a profile's environment holds,
	// nor the operator's token file.
	// Leads never take the agents' caveman voice: off even if a caveman plugin is installed for this user. Nor the
	// caveman engine: ANTHROPIC_BASE_URL (a bare name is unset) is never passed on from fleetd's own environment.
	env := []string{"FLEET_TOKEN=", "FLEET_OPERATOR_TOKEN=", "FLEET_TOKEN_FILE=" + file, "FLEETD_URL=http://" + f.cfg.Listen,
		"CAVEMAN_DEFAULT_MODE=off", "ANTHROPIC_BASE_URL"}
	env = append(env, f.cfg.Leads.Env...)
	if f.cfg.Leads.User == "" && f.cfg.Leads.SharedUser != config.SharedUserAccepted {
		f.Log("WARNING: lead %s: %s", leadName(p.ID), LeadUserWarning)
	}
	dir := filepath.Join(f.cfg.Code, p.Repo)
	if td, ok := d.(trustDesk); ok {
		if err := td.Trust(ctx, f.cfg.Leads.User, dir); err != nil {
			f.Log("WARNING: lead %s may stop at Claude Code's trust dialog: %v", p.ID, err)
		}
	}
	s, err := d.Create(ctx, fleetapi.DeskCreate{Name: leadName(p.ID), Dir: dir, Command: cmd,
		Label: "lead " + p.ID, Env: env, User: f.cfg.Leads.User})
	if err != nil {
		return "", fmt.Errorf("starting the lead: %w", err)
	}
	if err := f.installLeadSkill(ctx, d); err != nil {
		f.Log("lead %s: the %s skill: %v", p.ID, leadSkillName, err)
	}
	p.Lead = s.Name
	f.sawLead(p, firstNonEmpty(how.Resume, s.Claude))
	f.goPass(&f.proj.wg, func(ctx context.Context) { f.briefLeadSoon(ctx, p, how.Note) })
	return s.Name, nil
}

// installLeadSkill writes the fleet-lead skill into the lead's ~/.claude/skills, beside the skills there: the desk's
// own, or with leads.user that user's, written as them. A desk that installs no skills gets none.
func (f *Fleet) installLeadSkill(ctx context.Context, d LeadDesk) error {
	s, ok := d.(skillDesk)
	if !ok {
		return nil
	}
	return s.InstallSkill(ctx, f.cfg.Leads.User, leadSkillName, leadSkill)
}

// leadBrief is the lead's first message: its project, where its plan and specs are, and its skill.
func (f *Fleet) leadBrief(p ledger.Project) string {
	plan := firstNonEmpty(p.PlanPath, f.cfg.Projects.PlanPath)
	people, err := f.db.ProjectPeople(p.ID)
	if err != nil {
		f.Log("the contacts and brief of %s: %v", p.ID, err)
	}
	approves := "The operator approves the breakdown and every spec change. "
	if people.Brief != "" {
		approves = "" // the brief says who does
	}
	text := fmt.Sprintf("You are %s, the lead of project %s: repo %s, base %s. Its plan is %s in the repo, read from %s; "+
		"its specs are under the plan's specs: dir (default %s). Use the %s skill: it is your manual, with every fleetctl "+
		"command you need. %sBefore you decide something, look it up: "+
		"fleetctl memory recall \"<a few words>\" has the project's own notes and what all share. Start with: fleetctl project show %s",
		leadOf(p), p.ID, p.Repo, p.Base, plan, p.Base, f.cfg.Projects.SpecsDir, leadSkillName, approves, p.ID)
	text += contactLines(people.Contacts)
	if people.Brief != "" {
		text += "\n\n" + people.Brief
	}
	return text
}

// leadBriefTries and leadBriefEvery pace the first brief while the lead's Claude Code starts and cannot take it yet.
var (
	leadBriefTries = 36
	leadBriefEvery = 5 * time.Second
)

// briefLeadSoon gives a just-started lead its brief, then note when set, trying again while its session starts.
func (f *Fleet) briefLeadSoon(ctx context.Context, p ledger.Project, note string) {
	briefed := false
	for i := 0; i < f.leadBriefTries; i++ {
		var err error
		if !briefed {
			err = f.briefLead(ctx, p)
			briefed = err == nil
		}
		if briefed && note != "" {
			err = f.tellLeadDesk(ctx, f.leadDesk(), p.Lead, note)
		}
		if err == nil {
			return
		}
		if lost(err) { // it would go wrong the next time too, and may have arrived wrong
			f.wentAstray(ctx, fleetdAgent, p.Lead, "", err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(f.leadBriefEvery):
		}
	}
	f.Log("lead %s: no brief: its session took no message", p.ID)
}

// leadBriefMu keeps two calls from both sending a lead its brief.
var leadBriefMu sync.Mutex

// briefLead tells the lead its brief once per desk session (by name and start): a restart, or another call, sends
// none again.
func (f *Fleet) briefLead(ctx context.Context, p ledger.Project) error {
	d := f.leadDesk()
	if d == nil || p.Lead == "" {
		return errors.New("no lead")
	}
	l, err := d.List(ctx, 0)
	if err != nil {
		return err
	}
	key := ""
	for _, s := range l.Sessions {
		if s.Name == p.Lead {
			if s.Owner != "" { // the chat API started it, for a member of a group
				return fmt.Errorf("desk session %s is %s's: not this project's lead", p.Lead, s.Owner)
			}
			key = fmt.Sprintf("%s %d\n", s.Name, s.Created.UnixNano())
		}
	}
	if key == "" {
		return fmt.Errorf("no desk session %s", p.Lead)
	}
	if _, err := f.leadToken(p.ID); err != nil { // also checks the id is a file name
		return err
	}
	file := filepath.Join(f.leadsDir(), p.ID+".briefed")
	briefed := func() bool {
		b, err := os.ReadFile(file)
		return err == nil && string(b) == key
	}
	if briefed() {
		return nil
	}
	bases := f.leadBases(ctx, p) // fresh.go; before the lock, as it may wait for a source
	leadBriefMu.Lock()
	defer leadBriefMu.Unlock()
	if briefed() {
		return nil
	}
	people, err := f.db.ProjectPeople(p.ID)
	if err != nil { // it goes out once: whole, or later
		return err
	}
	text := f.leadBrief(p)
	if bases != "" {
		text += "\n\n" + syncNotePrefix + bases
	}
	if err := f.tellLeadDesk(ctx, d, p.Lead, text); err != nil {
		return err
	}
	f.event(p.Lead, "fleet.lead_briefed", "", map[string]string{"project": p.ID})
	if err := f.db.ContactsHeard(p.ID, people); err != nil {
		f.Log("contacts of %s: %v", p.ID, err)
	}
	return os.WriteFile(file, []byte(key), 0o600)
}

// leadState is the lead's desk session's status: busy, idle, stopped, or gone.
func (f *Fleet) leadState(ctx context.Context, lead string) string {
	d := f.leadDesk()
	if d == nil || lead == "" {
		return ""
	}
	l, err := d.List(ctx, 0)
	if err != nil {
		return ""
	}
	for _, s := range l.Sessions {
		if s.Name != lead || s.Owner != "" { // a member's own session is no lead
			continue
		}
		switch {
		case !s.Running:
			return "stopped"
		case s.Busy:
			return "busy"
		}
		return "idle"
	}
	return "gone"
}

// leadIsOurs is an error when the session by the lead's name is somebody's own: it hears nothing of the project.
func (f *Fleet) leadIsOurs(ctx context.Context, p ledger.Project) error {
	l, err := f.leadDesk().List(ctx, 0)
	if err != nil {
		return err
	}
	for _, s := range l.Sessions {
		if s.Name == p.Lead && s.Owner != "" {
			return fmt.Errorf("desk session %s is %s's: not this project's lead", p.Lead, s.Owner)
		}
	}
	return nil
}

// tellLead tells a project's lead something; with no lead to reach, the operator is told.
func (f *Fleet) tellLead(ctx context.Context, p ledger.Project, text string, now time.Time) {
	if cur, err := f.db.Project(p.ID); err == nil && cur.State == ledger.ProjectClosed {
		return
	}
	if d := f.leadDesk(); d != nil && p.Lead != "" {
		_ = f.briefLead(ctx, p) // the brief comes first, as a restart may have cut it off
		err := f.leadIsOurs(ctx, p)
		if err == nil {
			err = f.tellLeadDesk(ctx, d, p.Lead, text)
		}
		if err == nil {
			f.event(p.Lead, "fleet.lead_told", "", map[string]string{"project": p.ID, "text": clip(text, 200)})
			return
		}
		f.Log("tell lead %s: %v", p.Lead, err)
	}
	if f.notify != nil && f.firstAlert("project "+p.ID+": "+text, now) {
		if err := f.notify.Notify(ctx, "project "+p.ID+": "+text); err != nil {
			f.Log("notify: %v", err)
		}
	}
}

// leadsDir holds the leads' token files: fleetd's state dir, or leads.token_dir when leads run as a user of their own.
func (f *Fleet) leadsDir() string {
	if f.cfg.Leads.User != "" {
		return f.cfg.Leads.TokenDir
	}
	return filepath.Join(f.cfg.StateDir, "leads")
}

// leadToken is the file with a project lead's token, made once: scope lead, which may queue merges, run tasks and
// read, and never decides an approval.
func (f *Fleet) leadToken(project string) (string, error) {
	if project == "" || project != filepath.Base(project) || strings.HasPrefix(project, ".") {
		return "", fmt.Errorf("project %q is no file name", project)
	}
	f.proj.tokens.Lock()
	defer f.proj.tokens.Unlock()
	if p, err := f.db.Project(project); err == nil && p.State == ledger.ProjectClosed {
		return "", fmt.Errorf("project %s is closed: its lead has no token", project)
	}
	file := filepath.Join(f.leadsDir(), project+".token")
	if b, err := os.ReadFile(file); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return file, nil
	}
	if err := os.MkdirAll(f.leadsDir(), 0o700); err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tmp := file + ".new"
	mode := os.FileMode(0o600)
	if f.cfg.Leads.User != "" {
		mode = 0o640 // the lead's user reads it through token_dir's group
	}
	if err := os.WriteFile(tmp, []byte(hex.EncodeToString(raw)+"\n"), mode); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, file); err != nil {
		return "", err
	}
	f.proj.mu.Lock()
	f.proj.leads = nil // read again
	f.proj.mu.Unlock()
	f.rightsMoved() // an earlier token of the lead's is no good now
	return file, nil
}

// leadOfToken is the project whose lead holds token, from the leads' token files; ok is false for any other token.
func (f *Fleet) leadOfToken(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	if f.proj.leads == nil {
		f.proj.leads = map[string]string{}
		fs, _ := filepath.Glob(filepath.Join(f.leadsDir(), "*.token"))
		for _, file := range fs {
			if b, err := os.ReadFile(file); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
				sum := sha256.Sum256([]byte(strings.TrimSpace(string(b))))
				f.proj.leads[hex.EncodeToString(sum[:])] = strings.TrimSuffix(filepath.Base(file), ".token")
			}
		}
	}
	sum := sha256.Sum256([]byte(token))
	got := hex.EncodeToString(sum[:])
	for h, p := range f.proj.leads {
		if subtle.ConstantTimeCompare([]byte(h), []byte(got)) == 1 {
			return p, true
		}
	}
	return "", false
}

// LeadProject is the project a lead's token is for; a closed project's token is refused, whatever file holds it.
func (f *Fleet) LeadProject(token string) (string, bool) {
	p, ok := f.leadOfToken(token)
	if !ok {
		return "", false
	}
	if cur, err := f.db.Project(p); err == nil && cur.State == ledger.ProjectClosed {
		return "", false
	}
	return p, true
}

// TaskProject is the project a task is filed under (tasks.project), if any.
func (f *Fleet) TaskProject(task string) (string, bool) { return f.db.TaskProject(task) }

// TaskFiled is TaskProject for a caller to whom no project ("") and a ledger
// that cannot be read are not the same.
func (f *Fleet) TaskFiled(task string) (string, error) { return f.db.TaskFiled(task) }

// leadProject is the project whose lead from is, "" for anyone else. A
// lead-<name> of no project known is a lead still: it never passes as the operator.
func (f *Fleet) leadProject(from string) (string, error) {
	if from == "" || strings.Contains(from, "@") {
		return "", nil
	}
	all, err := f.db.Projects(true)
	if err != nil {
		return "", err
	}
	if q := leadCalled(all, from); q != nil {
		return q.ID, nil
	}
	if p, ok := strings.CutPrefix(from, fleetapi.LeadPrefix); ok && p != "" {
		return p, nil
	}
	return "", nil
}

// leadWork is the project of a task its project's lead gave, "" for any other task.
func (f *Fleet) leadWork(t *ledger.Task) string {
	p, err := f.leadProject(t.Assigner)
	if err != nil || p == "" {
		return ""
	}
	if in, ok := f.db.TaskProject(t.ID); ok && in != p {
		return ""
	}
	return p
}
