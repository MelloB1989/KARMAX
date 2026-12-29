package fleetctl

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

const projectUsage = `project add <id> --repo R [--plan P] [--base B] [--contacts FILE] [--brief FILE] | project contacts <id> <file.json> | project ls [--all] | project show <id> | project time <id> [--json] | project import <id> | project dispatch <id> <plan-task> | project task <id> <plan-task> --by <task> | project close <id> [--now] [--outcome shipped|dropped [--merged a,b] [--reason R]] | project reopen <id> | project lead <id> --restart`

// projectCmd is project, threads, block and park: big projects, their links and their agents' threads.
func projectCmd(cmd string, args []string) error {
	switch cmd {
	case "threads":
		return threadsCmd(args)
	case "block":
		return blockCmd(args)
	case "park":
		return parkCmd(args)
	}
	if len(args) == 0 {
		return errors.New("usage: fleetctl " + projectUsage)
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "add":
		var in fleetapi.ProjectAdd
		var contacts, brief string
		_, pos, err := flags("project add", args, func(fs *flag.FlagSet) {
			fs.StringVar(&in.Repo, "repo", "", "")
			fs.StringVar(&in.Plan, "plan", "", "")
			fs.StringVar(&in.Base, "base", "", "")
			fs.StringVar(&contacts, "contacts", "", "")
			fs.StringVar(&brief, "brief", "", "")
		})
		if err != nil {
			return err
		}
		if len(pos) < 1 || in.Repo == "" {
			return errors.New("usage: fleetctl project add <id> --repo R [--plan P] [--base B] [--contacts FILE] [--brief FILE]")
		}
		in.ID = pos[0]
		if contacts != "" {
			if in.Contacts, err = contactsFile(contacts); err != nil {
				return err
			}
		}
		if brief != "" {
			b, err := os.ReadFile(brief)
			if err != nil {
				return err
			}
			in.Brief = string(b)
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var s fleetapi.ProjectSummary
		if err := c.Do("POST", fleetapi.PathProjects, in, &s); err != nil {
			return err
		}
		fmt.Printf("added %s: repo %s, base %s, lead %s, %d plan tasks\n", s.ID, s.Repo, s.Base, dash(s.Lead), total(s.Counts))
		if s.Note != "" {
			fmt.Println("note: " + s.Note)
		}
		return nil
	case "contacts":
		if len(args) != 2 {
			return errors.New("usage: fleetctl project contacts <id> <file.json>")
		}
		l, err := contactsFile(args[1])
		if err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		if err := c.Do("PUT", fleetapi.PathProject+url.PathEscape(args[0])+"/contacts", l, &l); err != nil {
			return err
		}
		fmt.Printf("%s has %d contacts\n", args[0], len(l))
		return nil
	case "ls":
		var all, asJSON bool
		if _, _, err := flags("project ls", args, func(fs *flag.FlagSet) {
			fs.BoolVar(&all, "all", false, "")
			fs.BoolVar(&asJSON, "json", false, "")
		}); err != nil {
			return err
		}
		path := fleetapi.PathProjects
		if all {
			path += "?all=1"
		}
		return getAndPrint(jsonFlag(asJSON), path, func(raw json.RawMessage) error {
			var ps []fleetapi.ProjectSummary
			if err := json.Unmarshal(raw, &ps); err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "PROJECT\tSTATE\tREPO\tLEAD\tMERGED\tWORKING\tBLOCKED\tPARKED\tQUEUE")
			for _, p := range ps {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d/%d\t%d\t%d\t%d\t%d\n", p.ID, stateLine(p), p.Repo, leadLine(p), p.Counts["merged"], total(p.Counts),
					p.Counts["working"], p.Blocked, p.Parked, p.Queue)
			}
			return w.Flush()
		})
	case "show":
		var asJSON bool
		_, pos, err := flags("project show", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, "project show <id> [--json]"); err != nil {
			return err
		}
		return getAndPrint(jsonFlag(asJSON), fleetapi.PathProject+url.PathEscape(pos[0]), func(raw json.RawMessage) error {
			var d fleetapi.ProjectDetail
			if err := json.Unmarshal(raw, &d); err != nil {
				return err
			}
			return printProject(os.Stdout, d)
		})
	case "time":
		var asJSON bool
		_, pos, err := flags("project time", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, "project time <id> [--json]"); err != nil {
			return err
		}
		return getAndPrint(jsonFlag(asJSON), fleetapi.PathProject+url.PathEscape(pos[0])+"/time", func(raw json.RawMessage) error {
			var t fleetapi.ProjectTime
			if err := json.Unmarshal(raw, &t); err != nil {
				return err
			}
			printProjectTime(os.Stdout, t, time.Local)
			return nil
		})
	case "import":
		_, pos, err := flags("project import", args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "project import <id>"); err != nil {
			return err
		}
		return post(fleetapi.PathProject+url.PathEscape(pos[0])+"/import", nil)
	case "dispatch":
		_, pos, err := flags("project dispatch", args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 2, "project dispatch <id> <plan-task>"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var pt fleetapi.PlanTask
		if err := c.Do("POST", fleetapi.PathProject+url.PathEscape(pos[0])+"/dispatch", fleetapi.ProjectDispatch{Task: pos[1]}, &pt); err != nil {
			return err
		}
		fmt.Printf("%s: %s, task %s on %s\n", pt.ID, pt.State, dash(pt.Task), dash(pt.Agent))
		return nil
	case "task":
		in := fleetapi.PlanTaskBy{From: sessionName()}
		_, pos, err := flags("project task", args, func(fs *flag.FlagSet) { fs.StringVar(&in.By, "by", "", "") })
		if err != nil {
			return err
		}
		if len(pos) != 2 || in.By == "" {
			return errors.New("usage: fleetctl project task <id> <plan-task> --by <task>")
		}
		in.Task = pos[1]
		c, err := newClient()
		if err != nil {
			return err
		}
		var pt fleetapi.PlanTask
		if err := c.Do("POST", fleetapi.PathProject+url.PathEscape(pos[0])+"/task", in, &pt); err != nil {
			return err
		}
		fmt.Printf("%s: %s, task %s on %s\n", pt.ID, pt.State, dash(pt.Task), dash(pt.Agent))
		return nil
	case "close":
		var in fleetapi.ProjectClose
		_, pos, err := flags("project close", args, func(fs *flag.FlagSet) {
			fs.BoolVar(&in.Now, "now", false, "")
			fs.StringVar(&in.Outcome, "outcome", "", "")
			fs.StringVar(&in.Reason, "reason", "", "")
			fs.Func("merged", "", func(v string) error {
				in.Merged = append([]string{}, in.Merged...)
				for _, id := range strings.Split(v, ",") {
					if id = strings.TrimSpace(id); id != "" {
						in.Merged = append(in.Merged, id)
					}
				}
				return nil
			})
		})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "project close <id> [--now] [--outcome shipped|dropped [--merged a,b] [--reason R]]"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var s fleetapi.ProjectSummary
		if err := c.Do("POST", fleetapi.PathProject+url.PathEscape(pos[0])+"/close", in, &s); err != nil {
			return err
		}
		if s.State == fleetapi.ProjectClosed && s.Note != "" {
			fmt.Printf("closed %s: %s\n", s.ID, s.Note)
		} else if s.State == fleetapi.ProjectClosed {
			fmt.Printf("closed %s: its lead's conversation is kept; fleetctl project reopen %s brings it back\n", s.ID, s.ID)
		} else {
			fmt.Printf("%s closes at %s unless more work is added; --now closes it at once\n", s.ID, clock(s.CloseAt))
		}
		return nil
	case "lead":
		var restart bool
		_, pos, err := flags("project lead", args, func(fs *flag.FlagSet) { fs.BoolVar(&restart, "restart", false, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, "project lead <id> --restart"); err != nil {
			return err
		}
		if !restart {
			return errors.New("usage: fleetctl project lead <id> --restart")
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var s fleetapi.ProjectSummary
		if err := c.Do("POST", fleetapi.PathProject+url.PathEscape(pos[0])+"/lead", nil, &s); err != nil {
			return err
		}
		fmt.Printf("restarted the lead of %s: %s, %s\n", s.ID, dash(s.Lead), s.Note)
		return nil
	case "reopen":
		_, pos, err := flags("project reopen", args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "project reopen <id>"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var s fleetapi.ProjectSummary
		if err := c.Do("POST", fleetapi.PathProject+url.PathEscape(pos[0])+"/reopen", nil, &s); err != nil {
			return err
		}
		fmt.Printf("reopened %s: lead %s, %s\n", s.ID, dash(s.Lead), s.Note)
		return nil
	}
	return fmt.Errorf("unknown project command %q (want add, ls, show, import, dispatch, task, close, reopen or lead)", sub)
}

// stateLine is a project's state, with when it closes or closed.
func stateLine(p fleetapi.ProjectSummary) string {
	switch {
	case p.State == fleetapi.ProjectClosed:
		if p.Outcome != "" {
			return "closed, " + p.Outcome + " " + clock(p.ClosedAt)
		}
		return "closed " + clock(p.ClosedAt)
	case !p.CloseAt.IsZero():
		return p.State + ", closes " + clock(p.CloseAt)
	}
	return p.State
}

func total(counts map[string]int) (n int) {
	for k, c := range counts {
		if k != "cancelled" {
			n += c
		}
	}
	return n
}

func leadLine(p fleetapi.ProjectSummary) string {
	if p.Lead == "" {
		return "-"
	}
	if p.LeadState == "" {
		return p.Lead
	}
	return p.Lead + " (" + p.LeadState + ")"
}

// printProject is project show: the summary, each milestone's tasks, the links still open and any loops.
func printProject(out io.Writer, d fleetapi.ProjectDetail) error {
	s := d.Summary
	fmt.Fprintf(out, "%s  %s  repo %s  base %s  plan %s  lead %s\n", s.ID, stateLine(s), s.Repo, s.Base, dash(shortSHA(s.PlanCommit)), leadLine(s))
	if s.Source != "" {
		last := "never fetched"
		if !s.Fetched.IsZero() {
			last = fmt.Sprintf("last fetched %s, %d min ago", clock(s.Fetched), int(time.Since(s.Fetched).Minutes()))
		}
		fmt.Fprintf(out, "source %s, %s\n", s.Source, last)
	}
	fmt.Fprintf(out, "%d/%d merged, %d blocked, %d parked, %d in the merge queue, %d approvals, %d jobs running, %d queued\n",
		s.Counts["merged"], total(s.Counts), s.Blocked, s.Parked, s.Queue, s.Approvals, s.Jobs, s.JobsQueued)
	for _, c := range d.Contacts {
		fmt.Fprintf(out, "%s: %s", c.Role, firstOf(c.Name, c.Login, c.Email))
		if len(c.AskAbout) > 0 {
			fmt.Fprintf(out, " (ask about %s)", strings.Join(c.AskAbout, ", "))
		}
		fmt.Fprintln(out)
	}
	for _, m := range s.Milestones {
		fmt.Fprintf(out, "\n%s  %s  %s  %d/%d merged\n", m.ID, m.Title, m.State, m.Done, m.Total)
		w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "  TASK\tSTATE\tAGENT\tFLEET TASK\tWAITS ON\tMSGS\tNOTE")
		for _, t := range d.Tasks {
			if t.Milestone != m.ID {
				continue
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%d\t%s\n", t.ID, t.State, dash(t.Agent), dash(t.Task), dash(strings.Join(t.WaitsOn, ",")), t.Messages, clip(t.Note, 60))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	var open []fleetapi.TaskLink
	for _, l := range d.Links {
		if l.Resolved.IsZero() && l.Kind == "blocked_on" {
			open = append(open, l)
		}
	}
	if len(open) > 0 {
		fmt.Fprintln(out, "\nblocked:")
		for _, l := range open {
			fmt.Fprintf(out, "  %s waits on %s since %s (%s): %s\n", l.Src, l.Dst, clock(l.At), dash(l.By), l.Reason)
		}
	}
	for _, ring := range d.Loops {
		fmt.Fprintf(out, "\nloop: %s -> %s\n", strings.Join(ring, " -> "), ring[0])
	}
	return nil
}

func shortSHA(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

// threadsCmd lists messages between agents; --follow keeps printing new ones.
func threadsCmd(args []string) error {
	var q fleetapi.ThreadQuery
	var follow, asJSON bool
	if _, _, err := flags("threads", args, func(fs *flag.FlagSet) {
		fs.StringVar(&q.Project, "project", "", "")
		fs.StringVar(&q.Task, "task", "", "")
		fs.StringVar(&q.Agent, "agent", "", "")
		fs.StringVar(&q.Kind, "kind", "", "")
		fs.Int64Var(&q.Thread, "thread", 0, "")
		fs.BoolVar(&follow, "follow", false, "")
		fs.BoolVar(&asJSON, "json", false, "")
	}); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	for {
		v := url.Values{}
		for k, s := range map[string]string{"project": q.Project, "task": q.Task, "agent": q.Agent, "kind": q.Kind} {
			if s != "" {
				v.Set(k, s)
			}
		}
		if q.Thread != 0 {
			v.Set("thread", fmt.Sprint(q.Thread))
		}
		if q.After != 0 {
			v.Set("after", fmt.Sprint(q.After))
		}
		var ms []fleetapi.ThreadMessage
		err := c.Do("GET", fleetapi.PathThreads+"?"+v.Encode(), nil, &ms)
		if err != nil && (!follow || !retryable(err)) {
			return err
		}
		for _, m := range ms {
			if asJSON {
				b, _ := json.Marshal(m)
				fmt.Println(string(b))
			} else {
				printThreadMessage(os.Stdout, m)
			}
			q.After = m.ID
		}
		if !follow {
			return nil
		}
		time.Sleep(2 * time.Second)
	}
}

// printThreadMessage is one line: id, time, who to whom with their tasks, kind, thread, and where it got to.
func printThreadMessage(out io.Writer, m fleetapi.ThreadMessage) {
	end := func(name, task string) string {
		if task == "" {
			return name
		}
		return name + " (" + task + ")"
	}
	where := "sent"
	switch {
	case !m.Read.IsZero():
		where = "read " + clock(m.Read)
	case m.Held:
		where = "held"
	case m.Error != "":
		where = "failed: " + m.Error
	case !m.Delivered.IsZero():
		where = "delivered"
	}
	thread := ""
	if m.Thread != 0 && m.Thread != m.ID {
		thread = fmt.Sprintf(" [thread #%d, re #%d]", m.Thread, m.ReplyTo)
	}
	fmt.Fprintf(out, "#%d %s %s -> %s %s%s (%s): %s\n", m.ID, clock(m.Sent), end(m.From, m.FromTask), end(m.To, m.ToTask), m.Kind, thread, where, m.Text)
}

// handoffText is --handoff's file, "-" for stdin.
func handoffText(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return "", fmt.Errorf("handoff: %w", err)
	}
	return string(b), nil
}

// blockCmd records that this agent's task waits on another's, and tells the agent there.
func blockCmd(args []string) error {
	in := fleetapi.BlockRequest{From: sessionName()}
	var handoff string
	_, pos, err := flags("block", args, func(fs *flag.FlagSet) {
		fs.StringVar(&in.On, "on", "", "")
		fs.BoolVar(&in.Park, "park", false, "")
		fs.StringVar(&handoff, "handoff", "", "")
	})
	if err != nil {
		return err
	}
	if in.On == "" || len(pos) == 0 {
		return errors.New(`usage: fleetctl block --on <task|plan-task> "<what you need>" [--park --handoff FILE]`)
	}
	in.Reason = strings.Join(pos, " ")
	if in.Handoff, err = handoffText(handoff); err != nil {
		return err
	}
	if in.Handoff != "" && !in.Park {
		return errors.New("--handoff goes with --park")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var l fleetapi.TaskLink
	if err := c.Do("POST", fleetapi.PathBlock, in, &l); err != nil {
		return err
	}
	fmt.Printf("blocked: %s waits on %s (link %d)\n", l.Src, l.Dst, l.ID)
	if in.Park {
		fmt.Println("parked: your slot is freed when this turn ends; fleetd resumes this session when the blocker lands")
	}
	return nil
}

// parkCmd frees this agent's slot with a handoff; fleetd resumes the session when its links resolve.
func parkCmd(args []string) error {
	var handoff string
	_, pos, err := flags("park", args, func(fs *flag.FlagSet) { fs.StringVar(&handoff, "handoff", "", "") })
	if err != nil {
		return err
	}
	in := fleetapi.ParkRequest{From: sessionName()}
	if in.Handoff, err = handoffText(handoff); err != nil {
		return err
	}
	if in.Handoff == "" {
		in.Handoff = strings.Join(pos, " ")
	}
	if strings.TrimSpace(in.Handoff) == "" {
		return errors.New(`usage: fleetctl park --handoff FILE | park "<where you got to>"`)
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	if err := c.Do("POST", fleetapi.PathPark, in, nil); err != nil {
		return err
	}
	fmt.Println("parked: your slot is freed when this turn ends; fleetd resumes this session when what you wait on lands")
	return nil
}
