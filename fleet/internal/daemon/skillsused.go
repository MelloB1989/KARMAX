package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

// Which skills an agent opened, read from its session's transcript when its task reports and when the session is
// archived, and from a lead's when a task reports to it and when its project closes.

// skillsReadTimeout is how long a report waits for its agent's transcript.
const skillsReadTimeout = 15 * time.Second

// Pieces of a lead's transcript: one line is at most the larger.
const (
	leadPiece    = 4 << 20
	leadPieceMax = 64 << 20
)

// pulled is a box that keeps the transcript the archive pulled.
type pulled struct {
	Box
	tr *agent.Transcript
}

func (p *pulled) PullTranscript(ctx context.Context, sid string) (*agent.Transcript, error) {
	tr, err := p.Box.PullTranscript(ctx, sid)
	p.tr = tr
	return tr, err
}

// keepSkills files the skills a transcript, its subagents' too, shows for each of the tasks. What was opened after a
// task closed is not that task's.
func (f *Fleet) keepSkills(tr *agent.Transcript, tasks []string, now time.Time) error {
	uses, failed, err := observe.Skills(bytes.NewReader(tr.Main))
	errs := []error{err}
	for _, name := range slices.Sorted(maps.Keys(tr.Sub)) {
		if strings.HasSuffix(name, ".jsonl") {
			u, x, err := observe.Skills(bytes.NewReader(tr.Sub[name]))
			uses, failed, errs = append(uses, u...), append(failed, x...), append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil { // half of it would say of a skill that it was not opened
		return err
	}
	for _, t := range tasks {
		began, ended, err := f.db.TaskSpan(t)
		if err != nil {
			return err
		}
		its := slices.DeleteFunc(slices.Clone(uses), func(u observe.SkillUse) bool { return !ended.IsZero() && u.At.After(ended) })
		if err := f.db.KeepSkillUses(ledger.SkillsOfTask, t, its, failed, began, now); err != nil {
			return err
		}
	}
	return nil
}

// skillsAtArchive files the skills of a session that ends: for its task, and for those that closed while it ran.
func (f *Fleet) skillsAtArchive(name, task string, tr *agent.Transcript, started, now time.Time) {
	if tr == nil {
		return
	}
	all, err := f.db.Tasks(false, name, 50)
	f.logErr("the skills of "+name+"'s tasks", err)
	var ids []string
	if task != "" {
		ids = append(ids, task)
	}
	for _, t := range all {
		if t.ID != task && !t.Closed.IsZero() && !started.IsZero() && t.Closed.After(started) {
			ids = append(ids, t.ID)
		}
	}
	f.logErr("the skills "+name+" opened", f.keepSkills(tr, ids, now))
}

// skillNotes reads which skills an agent that reports has opened, and says which of those its task was given it has not.
func (f *Fleet) skillNotes(ctx context.Context, from string, now time.Time) []string {
	task, sid := f.reportTask(from, now), f.State(from).SessionID
	b := f.box(from)
	if task == "" || sid == "" || b == nil {
		return nil
	}
	if p, ok := f.db.TaskProject(task); ok {
		f.goPass(&f.proj.wg, func(ctx context.Context) { f.keepLeadSkills(ctx, p, now) })
	}
	rctx, cancel := context.WithTimeout(ctx, skillsReadTimeout)
	defer cancel()
	tr, err := b.PullTranscript(rctx, sid)
	if err == nil {
		err = f.keepSkills(tr, []string{task}, now)
	}
	if errors.Is(err, agent.ErrNoTranscript) {
		return nil
	}
	if err != nil { // it is read again when the session is archived
		f.logErr("the skills "+from+" opened", err)
		return nil
	}
	s, err := f.skillsOf(task)
	if err != nil || s == nil || len(s.NotOpened) == 0 {
		f.logErr("the skills of task "+task, err)
		return nil
	}
	return []string{"given but not opened: " + strings.Join(s.NotOpened, ", ")}
}

// skillsOf is what is known of a task's skills; nil when it was given none and its session was not read.
func (f *Fleet) skillsOf(task string) (*fleetapi.TaskSkills, error) {
	entries, err := f.db.TaskSkills(task)
	if err != nil {
		return nil, err
	}
	opened, read, err := f.skillsOpened(ledger.SkillsOfTask, task)
	if err != nil || read == nil && len(entries) == 0 {
		return nil, err
	}
	s := &fleetapi.TaskSkills{Opened: opened, ReadAt: read}
	for _, e := range entries {
		name := parseEntry(e).name
		s.Given = append(s.Given, name)
		if read != nil && !slices.ContainsFunc(opened, func(u fleetapi.SkillUse) bool { return u.Skill == name }) {
			s.NotOpened = append(s.NotOpened, name)
		}
	}
	return s, nil
}

func (f *Fleet) skillsOpened(kind, ref string) (out []fleetapi.SkillUse, read *time.Time, _ error) {
	uses, at, err := f.db.SkillUses(kind, ref)
	if err != nil || at.IsZero() {
		return nil, nil, err
	}
	for _, u := range uses {
		out = append(out, fleetapi.SkillUse{Skill: u.Skill, First: u.First.UTC(), Times: u.Times, Early: u.Early})
	}
	at = at.UTC()
	return out, &at, nil
}

// mergedSkills is the skills of a plan task's earlier fleet tasks and its next one's: what was opened in any, and of the
// latest what it was given.
func mergedSkills(before, s *fleetapi.TaskSkills) *fleetapi.TaskSkills {
	if before == nil || s == nil {
		if s == nil {
			return before
		}
		return s
	}
	out := *s
	out.Opened = slices.Clone(before.Opened)
	for _, u := range s.Opened {
		i := slices.IndexFunc(out.Opened, func(o fleetapi.SkillUse) bool { return o.Skill == u.Skill })
		if i < 0 {
			out.Opened = append(out.Opened, u)
			continue
		}
		o := &out.Opened[i]
		if u.First.Before(o.First) {
			o.First = u.First
		}
		o.Times, o.Early = o.Times+u.Times, o.Early && u.Early
	}
	return &out
}

// transcriptDesk is a desk that reads a part of a session's transcript (*desk.Manager).
type transcriptDesk interface {
	TranscriptFrom(ctx context.Context, user, id string, from int64, limit int) ([]byte, error)
}

// keepLeadSkills files the skills a project's lead opened since the last look at its session.
func (f *Fleet) keepLeadSkills(ctx context.Context, project string, now time.Time) {
	p, err := f.db.Project(project)
	d, ok := f.leadDesk().(transcriptDesk)
	if err != nil || !ok || p.LeadSession == "" {
		return
	}
	f.proj.skillsMu.Lock()
	defer f.proj.skillsMu.Unlock()
	key := p.ID + " " + p.LeadSession
	for limit := leadPiece; ; {
		at := f.proj.skillsRead[key]
		b, err := d.TranscriptFrom(ctx, f.cfg.Leads.User, p.LeadSession, at, limit)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		whole := bytes.LastIndexByte(b, '\n') + 1 // a line half written is read the next time
		if err == nil && whole == 0 && len(b) == limit {
			if limit < leadPieceMax {
				limit = leadPieceMax
				continue
			}
			whole = len(b) // no line is that long
		}
		if err == nil {
			err = f.leadSkillsFrom(bytes.NewReader(b[:whole]), p, now)
		}
		if err != nil {
			f.logErr("the skills of lead "+p.Lead, err)
			return
		}
		if f.proj.skillsRead == nil {
			f.proj.skillsRead = map[string]int64{}
		}
		f.proj.skillsRead[key] = at + int64(whole)
		if len(b) < limit {
			return
		}
		limit = leadPiece
	}
}

func (f *Fleet) leadSkillsFrom(r io.Reader, p *ledger.Project, now time.Time) error {
	uses, failed, err := observe.Skills(r)
	if err != nil {
		return err
	}
	return f.db.KeepSkillUses(ledger.SkillsOfLead, p.ID, uses, failed, p.Created, now)
}

// keepLeadSkillsOf files the skills in a closed project's kept conversation.
func (f *Fleet) keepLeadSkillsOf(p ledger.Project, file string) {
	in, err := os.Open(file)
	if err != nil {
		return // none was kept, which the close says
	}
	defer in.Close()
	f.logErr("the skills of lead "+p.Lead, f.leadSkillsFrom(in, &p, time.Now()))
}
