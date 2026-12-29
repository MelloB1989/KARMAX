package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

const (
	skillsReadTimeout = 15 * time.Second // for a report to wait until its agent's transcript is fetched and read
	skillsReadMost    = 64 << 20         // bytes of a transcript, its subagents' too, that a report fetches: a longer one is read at the archive
)

// until reads from r while ctx lasts.
type until struct {
	ctx context.Context
	r   io.Reader
}

func (u until) Read(b []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(b)
}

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

// keepSkills files the skills that the transcript of an agent's session, its subagents' too, shows for a task and, when
// since says when the session began, for each that this agent was done with after that. A task's are those from while it
// was open on this agent, and from after the session was restored, if it was: what it did before, maybe elsewhere and for
// others, was read when it was archived. Times are to the second, so one of a span's first or last is left out: it may be
// another task's.
func (f *Fleet) keepSkills(ctx context.Context, name, sid, task string, tr *agent.Transcript, since, now time.Time) error {
	restored, err := f.db.RestoredAt(ctx, sid)
	if err != nil {
		return err
	}
	files := [][]byte{tr.Main}
	for _, file := range slices.Sorted(maps.Keys(tr.Sub)) {
		if strings.HasSuffix(file, ".jsonl") {
			files = append(files, tr.Sub[file])
		}
	}
	var uses []observe.SkillUse
	var failed []string
	for _, b := range files {
		u, x, err := observe.Skills(until{ctx, bytes.NewReader(b)})
		if err != nil { // half of it would say of a skill that it was not opened
			return err
		}
		uses, failed = append(uses, u...), append(failed, x...)
	}
	from := since
	if restored.After(from) {
		from = restored
	}
	tasks, err := f.db.AgentSpans(ctx, name, from)
	if err != nil {
		return err
	}
	for id, spans := range tasks {
		if id != task && (since.IsZero() || slices.ContainsFunc(spans, func(s ledger.Span) bool { return s.Ended.IsZero() })) {
			continue
		}
		var its []observe.SkillUse
		for _, u := range uses {
			at := u.At.Unix()
			if at > restored.Unix() && slices.ContainsFunc(spans, func(s ledger.Span) bool {
				return at > s.Began.Unix() && (s.Ended.IsZero() || at < s.Ended.Unix())
			}) {
				its = append(its, u)
			}
		}
		if err := f.db.KeepSkillUses(ctx, ledger.SkillsOfTask, id, its, failed, !restored.IsZero(), now); err != nil {
			return err
		}
	}
	return nil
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
	n, err := b.TranscriptSize(rctx, sid)
	if err == nil && n > skillsReadMost {
		err = fmt.Errorf("its transcript of %d MiB is more than a report waits for", n>>20)
	}
	var tr *agent.Transcript
	if err == nil {
		tr, err = b.PullTranscript(rctx, sid)
	}
	if err == nil {
		err = f.keepSkills(rctx, from, sid, task, tr, time.Time{}, now)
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
	opened, read, restored, err := f.skillsOpened(ledger.SkillsOfTask, task)
	if err != nil || read == nil && len(entries) == 0 {
		return nil, err
	}
	s := &fleetapi.TaskSkills{Opened: opened, ReadAt: read}
	for _, e := range entries {
		name := parseEntry(e).name
		s.Given = append(s.Given, name)
		if read != nil && !restored && !slices.ContainsFunc(opened, func(u fleetapi.SkillUse) bool { return u.Skill == name }) {
			s.NotOpened = append(s.NotOpened, name)
		}
	}
	return s, nil
}

func (f *Fleet) skillsOpened(kind, ref string) (out []fleetapi.SkillUse, read *time.Time, restored bool, _ error) {
	uses, at, restored, err := f.db.SkillUses(kind, ref)
	if err != nil || at.IsZero() {
		return nil, nil, false, err
	}
	for _, u := range uses {
		out = append(out, fleetapi.SkillUse{Skill: u.Skill, First: u.First.UTC(), Times: u.Times})
	}
	at = at.UTC()
	return out, &at, restored, nil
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
		o.Times += u.Times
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
			whole = len(b) // a line that long is passed over: it opens no skill
		} else if err == nil {
			err = f.leadSkillsFrom(ctx, bytes.NewReader(b[:whole]), p, now)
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

func (f *Fleet) leadSkillsFrom(ctx context.Context, r io.Reader, p *ledger.Project, now time.Time) error {
	uses, failed, err := observe.Skills(r)
	if err != nil {
		return err
	}
	uses = slices.DeleteFunc(uses, func(u observe.SkillUse) bool { return u.At.Unix() < p.Created.Unix() })
	return f.db.KeepSkillUses(ctx, ledger.SkillsOfLead, p.ID, uses, failed, false, now)
}

// keepLeadSkillsOf files the skills in a closed project's kept conversation.
func (f *Fleet) keepLeadSkillsOf(p ledger.Project, file string) {
	in, err := os.Open(file)
	if err != nil {
		return // none was kept, which the close says
	}
	defer in.Close()
	f.logErr("the skills of lead "+p.Lead, f.leadSkillsFrom(context.Background(), in, &p, time.Now()))
}
