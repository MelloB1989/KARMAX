package fleetctl

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// result is `fleetctl result <task>`: the task, its reports and its commits.
func result(args []string) error {
	var asJSON bool
	_, pos, err := flags("result", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "")
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleetctl result <task> [--json]")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var r daemon.TaskResult
	if err := c.do("GET", "/v1/tasks/"+url.PathEscape(pos[0]), nil, &r); err != nil {
		return err
	}
	if asJSON {
		return printJSON(r)
	}
	printResult(os.Stdout, r)
	return nil
}

func printSkillsUsed(w io.Writer, s *fleetapi.TaskSkills) {
	switch {
	case s == nil:
		return
	case s.ReadAt == nil:
		fmt.Fprintf(w, "skills given: %s (which were opened is not known yet)\n", shownSkills(s.Given))
		return
	case len(s.Opened) == 0:
		fmt.Fprintln(w, "skills opened: none")
	}
	for i, u := range s.Opened {
		head := "skills opened:"
		if i > 0 {
			head = "              "
		}
		times := fmt.Sprintf("%d×", u.Times)
		if u.Early {
			times += ", and on other work before"
		}
		fmt.Fprintf(w, "%s %s  %s, first %s\n", head, shownSkill(u.Skill), times, u.First.Local().Format("2006-01-02 15:04"))
	}
	if len(s.NotOpened) > 0 {
		fmt.Fprintf(w, "given but not opened: %s\n", shownSkills(s.NotOpened))
	}
}

func printResult(w *os.File, r daemon.TaskResult) {
	t := r.Task
	fmt.Fprintf(w, "task %s  agent %s  assigned by %s", t.ID, t.Agent, t.Assigner)
	if t.Repo != "" {
		fmt.Fprintf(w, "  repo %s", t.Repo)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "state %s", r.State)
	if t.Outcome != "" {
		fmt.Fprintf(w, " (%s)", t.Outcome)
	}
	if t.Branch != "" {
		fmt.Fprintf(w, "  branch %s", t.Branch)
	}
	if t.PR != "" {
		fmt.Fprintf(w, "  pr %s", t.PR)
	}
	fmt.Fprintln(w)
	printSkillsUsed(w, r.Skills)
	if len(r.Reports) == 0 {
		fmt.Fprintln(w, "no reports")
	}
	for _, m := range r.Reports {
		held := ""
		if m.Held {
			held = " (held: not delivered yet)"
		}
		fmt.Fprintf(w, "\n[%s] %s → %s%s%s:\n%s\n", m.At.Local().Format("2006-01-02 15:04:05"), m.From, m.To, kindTag(m.Kind), held, strings.TrimRight(m.Text, "\n"))
	}
	if len(r.Commits) > 0 {
		fmt.Fprintf(w, "\n%d commit(s) ahead of main:\n", r.Ahead)
		for _, c := range r.Commits {
			fmt.Fprintf(w, "  %s\n", c)
		}
	}
	if r.Stale != "" {
		fmt.Fprintf(w, "\nnot synced: %s\n", r.Stale)
	}
	if r.CommitsError != "" {
		fmt.Fprintf(w, "\ncommits unavailable: %s\n", r.CommitsError)
	}
}
