package fleetctl

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// mergePoll is how often a running merge is looked at again.
var mergePoll = 5 * time.Second

const mergeUse = "merge <task> [--project P] [--queue] [--learned \"<fact>\"|none]... [--wait D] [--json] | merge ls [--project P] [--all] [--json] | merge cancel <task> [--project P]"

// mergeCmd is `fleetctl merge <task> [--queue]`: queue a task's branch for its gates, or merge it once they are green;
// and `fleetctl merge ls`, the queue.
func mergeCmd(args []string) error {
	if len(args) > 0 && args[0] == "ls" {
		return mergeList(args[1:])
	}
	if len(args) > 0 && args[0] == "cancel" {
		return mergeCancel(args[1:])
	}
	var r fleetapi.MergeRequest
	var wait time.Duration
	var asJSON bool
	_, pos, err := flags("merge", args, func(fs *flag.FlagSet) {
		fs.StringVar(&r.Project, "project", "", "")
		fs.BoolVar(&r.Queue, "queue", false, "")
		fs.Func("learned", "", func(s string) error { r.Learned = append(r.Learned, s); return nil })
		fs.DurationVar(&wait, "wait", 30*time.Minute, "")
		fs.BoolVar(&asJSON, "json", false, "")
	})
	if err != nil {
		return err
	}
	if err := need(pos, 1, mergeUse); err != nil {
		return err
	}
	r.Task, r.From = pos[0], firstSet(os.Getenv("FLEET_AGENT"), "operator")
	c, err := newClient()
	if err != nil {
		return err
	}
	api := &hosts.API{C: c}
	m, err := api.Merge(context.Background(), r)
	if err != nil {
		return err
	}
	// A merge whose base moved runs its checks again before it lands: wait for it.
	for deadline := time.Now().Add(wait); !r.Queue && m.State == "running" && time.Now().Before(deadline); {
		time.Sleep(mergePoll)
		if m, err = mergeByID(c, m.Project, m.ID); err != nil {
			return err
		}
	}
	if asJSON {
		return printJSON(m)
	}
	return mergeTable(os.Stdout, []fleetapi.Merge{*m}, time.Now())
}

// mergeCancel is `fleetctl merge cancel <task>`: the operator ends an open merge, its checks, worktrees and ref.
func mergeCancel(args []string) error {
	var r fleetapi.MergeRequest
	_, pos, err := flags("merge cancel", args, func(fs *flag.FlagSet) {
		fs.StringVar(&r.Project, "project", "", "")
	})
	if err != nil {
		return err
	}
	if err := need(pos, 1, mergeUse); err != nil {
		return err
	}
	r.Task = pos[0]
	c, err := newClient()
	if err != nil {
		return err
	}
	var m fleetapi.Merge
	if err := c.Do("POST", fleetapi.PathMerges+"/cancel", r, &m); err != nil {
		return err
	}
	return mergeTable(os.Stdout, []fleetapi.Merge{m}, time.Now())
}

func mergeByID(c *hosts.Conn, project string, id int64) (*fleetapi.Merge, error) {
	var ms []fleetapi.Merge
	if err := c.Do("GET", fleetapi.PathMerges+"?project="+url.QueryEscape(project), nil, &ms); err != nil {
		return nil, err
	}
	for i := range ms {
		if ms[i].ID == id {
			return &ms[i], nil
		}
	}
	return nil, fmt.Errorf("merge %d is no longer listed", id)
}

func mergeList(args []string) error {
	var project string
	var all, asJSON bool
	if _, _, err := flags("merge ls", args, func(fs *flag.FlagSet) {
		fs.StringVar(&project, "project", "", "")
		fs.BoolVar(&all, "all", false, "")
		fs.BoolVar(&asJSON, "json", false, "")
	}); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	q := url.Values{"project": {project}}
	if !all {
		q.Set("open", "1")
	}
	var ms []fleetapi.Merge
	if err := c.Do("GET", fleetapi.PathMerges+"?"+q.Encode(), nil, &ms); err != nil {
		return err
	}
	if asJSON {
		return printJSON(ms)
	}
	return mergeTable(os.Stdout, ms, time.Now())
}

func mergeTable(w io.Writer, ms []fleetapi.Merge, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tPROJECT\tTASK\tSTATE\tREVIEW\tCI\tAPPROVAL\tBRANCH\tAGE\tNOTE")
	for _, m := range ms {
		task, approval := firstSet(m.Item, m.Task), "-"
		if m.Approval != 0 {
			approval = fmt.Sprint(m.Approval)
		}
		note := m.Error
		if m.State == "merged" {
			note = "at " + clipLine(m.MergeCommit, 12)
		} else if note == "" && m.Note != "" {
			note = m.Note
		} else if note == "" && m.ReviewNote != "" {
			note = "review: " + m.ReviewNote
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", m.ID, m.Project, task, m.State, m.Review, m.CI, approval, m.Branch,
			now.Sub(m.At).Round(time.Second), clipLine(note, 80))
	}
	if len(ms) == 0 {
		fmt.Fprintln(tw, "(no merges)")
	}
	return tw.Flush()
}

func firstSet(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
