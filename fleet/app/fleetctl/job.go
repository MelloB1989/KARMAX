package fleetctl

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// strList is a flag given more than once.
type strList []string

func (s *strList) String() string     { return strings.Join(*s, ",") }
func (s *strList) Set(v string) error { *s = append(*s, v); return nil }

const (
	jobRunUse = "job run [--cpu N --mem G --disk G --timeout D] [--secret NAME=s]… [--artifact GLOB]… [--kind build|test|check] [--detach] -- <cmd>"
	jobsUse   = "jobs [--project P] [--task T] [--state S] [--json]"
	jobLogUse = "job log <id> [--follow]"
)

// jobCmd is `fleetctl job run|ls|cancel|info|log`, `fleetctl jobs` and `fleetctl artifacts [add]`.
func jobCmd(cmd string, args []string) error {
	switch cmd {
	case "jobs":
		return jobsList(args)
	case "artifacts":
		if len(args) > 0 && args[0] == "add" {
			return artifactAdd(args[1:])
		}
		return artifactsList(args)
	}
	if len(args) == 0 {
		return fmt.Errorf("usage: fleetctl %s | job ls | job cancel <id> | job info <id> | %s", jobRunUse, jobLogUse)
	}
	switch sub, args := args[0], args[1:]; sub {
	case "run":
		return jobRun(args)
	case "ls":
		return jobsList(args)
	case "cancel":
		_, pos, err := flags("job cancel", args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "job cancel <id>"); err != nil {
			return err
		}
		return post(fleetapi.PathJob+url.PathEscape(pos[0])+"/cancel", map[string]string{})
	case "info":
		_, pos, err := flags("job info", args, func(fs *flag.FlagSet) { fs.Bool("json", true, "") }) // JSON either way
		if err != nil {
			return err
		}
		if err := need(pos, 1, "job info <id>"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var j fleetapi.Job
		if err := c.Do("GET", fleetapi.PathJob+url.PathEscape(pos[0]), nil, &j); err != nil {
			return err
		}
		return printJSON(j)
	case "log":
		var follow bool
		_, pos, err := flags("job log", args, func(fs *flag.FlagSet) { fs.BoolVar(&follow, "follow", false, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, jobLogUse); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return jobLog(ctx, c, pos[0], follow, os.Stdout, os.Stderr)
	default:
		return fmt.Errorf("unknown job command %q (fleetctl help)", sub)
	}
}

// jobRun submits a job for the worktree it is run in, streams its log and
// exits with the job's exit code.
func jobRun(args []string) error {
	var r fleetapi.JobRequest
	var mem, disk float64
	var timeout time.Duration
	var secrets, globs strList
	var detach bool
	_, pos, err := flags("job run", args, func(fs *flag.FlagSet) {
		fs.Float64Var(&r.CPU, "cpu", 0, "")
		fs.Float64Var(&mem, "mem", 0, "")
		fs.Float64Var(&disk, "disk", 0, "")
		fs.DurationVar(&timeout, "timeout", 0, "")
		fs.Var(&secrets, "secret", "")
		fs.Var(&globs, "artifact", "")
		fs.StringVar(&r.Kind, "kind", "build", "")
		fs.BoolVar(&detach, "detach", false, "")
	})
	if err != nil {
		return err
	}
	if err := need(pos, 1, jobRunUse); err != nil {
		return err
	}
	r.MemGB, r.DiskGB, r.TimeoutS, r.Secrets = mem, disk, int64(timeout/time.Second), secrets
	top, rel, err := worktreeRoot()
	if err != nil {
		return err
	}
	r.Dir, r.Cmd = top, shellJoin(pos)
	if rel != "." {
		r.Cmd = "cd " + shellQuote(rel) + " && " + r.Cmd
	}
	for _, g := range globs {
		r.Artifacts = append(r.Artifacts, path.Join(rel, g))
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var j fleetapi.Job
	if err := submitJob(c, r, &j, os.Stderr); err != nil {
		return err
	}
	if detach {
		fmt.Println(j.ID)
		return nil
	}
	fmt.Fprintf(os.Stderr, "job %s queued (cpu=%g mem=%gGB disk=%gGB)\n", j.ID, j.CPU, j.MemGB, j.DiskGB)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return followJob(ctx, c, j.ID, os.Stdout, os.Stderr)
}

// jobAwayFor is how long a job is followed while fleetd does not answer: a restart takes seconds.
var jobAwayFor = 5 * time.Minute

// jobAway is how fleetctl ends when fleetd was away and what became of the job is not known: no code of the job's.
const jobAway = 75

// submitJob sends a job once and never again: fleetd may have taken one that it did not answer.
func submitJob(c *hosts.Conn, r fleetapi.JobRequest, j *fleetapi.Job, stderr io.Writer) error {
	err := c.Do("POST", fleetapi.PathJobs, r, j)
	if err == nil || !retryable(err) {
		return err
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		fmt.Fprintf(stderr, "%v\nfleetd was not there to take the job: none was started. Run the command again when it is back.\n", err)
	} else {
		fmt.Fprintf(stderr, "%v\nfleetd went away before it gave the job an id: it may have started or not, and was not sent again. Look at `fleetctl jobs` before you run the command again.\n", err)
	}
	return exitCode{jobAway}
}

// jobReader reads about one job, over a restart of fleetd.
type jobReader struct {
	c      *hosts.Conn
	id     string
	stderr io.Writer
}

// get is a GET below the job's path. While fleetd does not answer it is tried again, for up to jobAwayFor; ctx ending
// ends that with ctx's error.
func (r jobReader) get(ctx context.Context, path string, out any) error {
	c := *r.c
	if c.Timeout == 0 {
		c.Timeout = time.Minute // these are answered at once: one that hangs is an outage too
	}
	defer func() { r.c.Base, r.c.Host, r.c.Reached, r.c.Looked = c.Base, c.Host, c.Reached, c.Looked }()
	var since time.Time
	for back := time.Second; ; back = min(back*2, 15*time.Second) {
		start := time.Now()
		err := c.Do("GET", fleetapi.PathJob+url.PathEscape(r.id)+path, nil, out)
		if err == nil || !retryable(err) {
			return err
		}
		if since.IsZero() {
			since = start
			fmt.Fprintf(r.stderr, "fleetd is restarting, your job %s goes on (a line may come twice or be missing here; the whole log: fleetctl job log %s)\n", r.id, r.id)
		}
		left := jobAwayFor - time.Since(since)
		if left <= 0 {
			fmt.Fprintf(r.stderr, "%v\nfleetd has not answered for %s. How job %s ended is not known here: do not start it again. When fleetd is back: fleetctl job info %s, and fleetctl job log %s --follow\n", err, jobAwayFor, r.id, r.id, r.id)
			return exitCode{jobAway}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(back, left)):
		}
	}
}

// followJob prints a job's log as it grows until the job ends; ctx ending
// (^C) cancels the job, checked on every turn, a busy log's too.
func followJob(ctx context.Context, c *hosts.Conn, id string, stdout, stderr io.Writer) error {
	cancel := func() error {
		fmt.Fprintf(stderr, "cancelling job %s\n", id)
		if err := c.Do("POST", fleetapi.PathJob+url.PathEscape(id)+"/cancel", map[string]string{}, nil); err != nil {
			return err
		}
		return exitCode{130}
	}
	read := jobReader{c, id, stderr}
	var off int64
	logs, state, host := true, "", ""
	for {
		if ctx.Err() != nil {
			return cancel()
		}
		if logs {
			var chunk struct {
				Text string `json:"text"`
				Next int64  `json:"next"`
			}
			err := read.get(ctx, fmt.Sprintf("/log?after=%d", off), &chunk)
			var se *hosts.StatusError
			var gone exitCode
			switch {
			case ctx.Err() != nil && err != nil:
				return cancel()
			case errors.As(err, &gone):
				return err
			case errors.As(err, &se) && (se.Code == http.StatusNotFound || se.Code == http.StatusNotImplemented):
				logs = false // an older fleetd: the log's tail comes with the end
			case err == nil:
				io.WriteString(stdout, chunk.Text)
				off = chunk.Next
				if chunk.Text != "" {
					continue
				}
			}
		}
		var j fleetapi.Job
		if err := read.get(ctx, "", &j); ctx.Err() != nil && err != nil {
			return cancel()
		} else if err != nil {
			return err
		}
		// host is where it was seen to run: it runs anew when that changes, also when its wait in between was not seen.
		if host != "" && (j.State == "queued" || j.State == "starting" || j.State == "running" && j.Host != host) {
			fmt.Fprintf(stderr, "job %s: its build host %s went away: it had begun and runs again from the start\n", id, host)
			host, off = "", 0
		}
		if j.State == "running" {
			host = j.Host
		}
		if j.State != state {
			if j.Host != "" && state == "" || j.State == "running" {
				fmt.Fprintf(stderr, "job %s %s%s\n", id, j.State, onHost(j.Host))
			}
			state = j.State
		}
		if jobEnded(j.State) {
			if logs {
				// What was written between the last read and the end.
				var chunk struct {
					Text string `json:"text"`
				}
				if read.get(ctx, fmt.Sprintf("/log?after=%d", off), &chunk) == nil {
					io.WriteString(stdout, chunk.Text)
				}
			}
			return jobResult(j, logs, stderr)
		}
		select {
		case <-ctx.Done():
			return cancel()
		case <-time.After(time.Second):
		}
	}
}

// jobLog prints a job's log so far; with follow, it keeps printing until the
// job ends or ctx does, and never cancels the job.
func jobLog(ctx context.Context, c *hosts.Conn, id string, follow bool, stdout, stderr io.Writer) error {
	read := jobReader{c, id, stderr}
	get := func(off int64, out any) error {
		if !follow {
			return c.Do("GET", fmt.Sprintf("%s%s/log?after=%d", fleetapi.PathJob, url.PathEscape(id), off), nil, out)
		}
		return read.get(ctx, fmt.Sprintf("/log?after=%d", off), out)
	}
	var off int64
	for {
		var chunk struct {
			Text string `json:"text"`
			Next int64  `json:"next"`
		}
		if err := get(off, &chunk); ctx.Err() != nil && err != nil {
			return nil
		} else if err != nil {
			return err
		}
		io.WriteString(stdout, chunk.Text)
		off = chunk.Next
		if chunk.Text != "" {
			continue
		}
		if !follow {
			return nil
		}
		var j fleetapi.Job
		if err := read.get(ctx, "", &j); ctx.Err() != nil && err != nil {
			return nil
		} else if err != nil {
			return err
		}
		if jobEnded(j.State) {
			// What was written between the last read and the end.
			if read.get(ctx, fmt.Sprintf("/log?after=%d", off), &chunk) == nil {
				io.WriteString(stdout, chunk.Text)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func onHost(h string) string {
	if h == "" {
		return ""
	}
	return " on " + h
}

func jobEnded(state string) bool {
	switch state {
	case "done", "failed", "cancelled", "timeout", "lost":
		return true
	}
	return false
}

// jobResult is how fleetctl ends for an ended job: its exit code, or 1 with why.
func jobResult(j fleetapi.Job, sawLog bool, stderr io.Writer) error {
	if j.State == "done" {
		return nil
	}
	msg := j.Error
	if sawLog {
		msg, _, _ = strings.Cut(msg, "\n--- log tail ---\n")
	}
	fmt.Fprintf(stderr, "job %s %s: %s\n", j.ID, j.State, msg)
	if j.ExitCode != nil && *j.ExitCode != 0 {
		return exitCode{*j.ExitCode}
	}
	return exitCode{1}
}

// worktreeRoot is the git worktree the current directory is in, and the
// directory's path inside it; outside git, the directory itself.
func worktreeRoot() (string, string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	cmd, err := safegit.Command(context.Background(), wd, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return wd, ".", nil // outside git, or a repo the gate refuses: the directory itself
	}
	out, err := cmd.Output()
	if err != nil {
		return wd, ".", nil
	}
	top := strings.TrimSpace(string(out))
	real, _ := filepath.EvalSymlinks(wd)
	rel, err := filepath.Rel(top, real)
	if err != nil || strings.HasPrefix(rel, "..") {
		return wd, ".", nil
	}
	return top, filepath.ToSlash(rel), nil
}

// shellJoin is one shell command from argv: a single argument is the command
// as written; several are quoted where they need it.
func shellJoin(argv []string) string {
	if len(argv) == 1 {
		return argv[0]
	}
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:,+@%") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func jobsList(args []string) error {
	var q fleetapi.JobQuery
	var asJSON bool
	if _, _, err := flags("jobs", args, func(fs *flag.FlagSet) {
		fs.StringVar(&q.Project, "project", "", "")
		fs.StringVar(&q.Task, "task", "", "")
		fs.StringVar(&q.State, "state", "", "")
		fs.BoolVar(&asJSON, "json", false, "")
	}); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	b, err := (&hosts.API{C: c}).Jobs(context.Background(), q)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(b)
	}
	return jobsTable(os.Stdout, b, time.Now())
}

func jobsTable(w io.Writer, b *fleetapi.JobBoard, now time.Time) error {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "HOST\tUP\tJOBS\tCPU\tMEM\tDISK\tCACHE")
	for _, h := range b.Hosts {
		up := "yes"
		switch {
		case h.Waking:
			up = "waking " + h.Name
		case h.Asleep:
			up = fleetapi.AsleepNote
		case h.Error != "":
			up = "error"
		case !h.Reachable:
			up = "no"
		}
		if h.Disabled {
			up += " (disabled)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%g/%g\t%g/%gG\t%g/%gG\t%.1fG (%d)\n", h.Name, up, h.Jobs, h.UsedCPU, h.CPU,
			h.UsedMemGB, h.MemGB, h.UsedDiskGB, h.DiskGB, h.CacheGB, h.CacheEntries)
	}
	for _, h := range b.Hosts {
		if h.Error != "" && !h.Waking {
			fmt.Fprintf(tw, "%s: %s\n", h.Name, h.Error)
		}
	}
	fmt.Fprintln(tw)
	fmt.Fprintln(tw, "JOB\tSTATE\tKIND\tAGENT\tTASK\tHOST\tAGE\tCMD\tWHY IT WAITS")
	for _, j := range b.Jobs {
		st := j.State
		if j.ExitCode != nil && *j.ExitCode != 0 {
			st += fmt.Sprintf(" (%d)", *j.ExitCode)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", j.ID, st, j.Kind, j.Agent, j.Task, j.Host,
			now.Sub(j.Queued).Round(time.Second), clipLine(j.Cmd, 60), j.Why)
	}
	if b.Waiting > 0 {
		fmt.Fprintf(tw, "\nthe oldest queued job has waited %s\n", b.Waiting.Round(time.Second))
	}
	return tw.Flush()
}

func clipLine(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func artifactsList(args []string) error {
	var project, task string
	var asJSON bool
	if _, _, err := flags("artifacts", args, func(fs *flag.FlagSet) {
		fs.StringVar(&project, "project", "", "")
		fs.StringVar(&task, "task", "", "")
		fs.BoolVar(&asJSON, "json", false, "")
	}); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	as, err := (&hosts.API{C: c}).Artifacts(context.Background(), project, task)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(as)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tSIZE\tTASK\tJOB\tNAME\tPATH")
	for _, a := range as {
		fmt.Fprintf(tw, "%d\t%s\t%d\t%s\t%s\t%s\t%s\n", a.ID, a.Kind, a.Size, a.Task, a.Job, a.Name, a.Path)
	}
	return tw.Flush()
}

// artifactAdd uploads a file as an artifact of the caller's task.
func artifactAdd(args []string) error {
	var kind string
	_, pos, err := flags("artifacts add", args, func(fs *flag.FlagSet) { fs.StringVar(&kind, "kind", "", "") })
	if err != nil {
		return err
	}
	if err := need(pos, 1, "artifacts add <file> [--kind screenshot|report|build|log|other]"); err != nil {
		return err
	}
	fh, err := os.Open(pos[0])
	if err != nil {
		return err
	}
	defer fh.Close()
	c, err := newClient()
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		err := mw.WriteField("kind", kind)
		if err == nil {
			var part io.Writer
			if part, err = mw.CreateFormFile("file", filepath.Base(pos[0])); err == nil {
				if _, err = io.Copy(part, fh); err == nil {
					err = mw.Close()
				}
			}
		}
		pw.CloseWithError(err)
	}()
	resp, err := c.Open(context.Background(), "POST", fleetapi.PathArtifacts, pr, map[string]string{"Content-Type": mw.FormDataContentType()})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var a fleetapi.Artifact
	if err := json.NewDecoder(resp.Body).Decode(&a); err != nil {
		return err
	}
	fmt.Printf("artifact %d: %s (%s, %d bytes)\n", a.ID, a.Name, a.Kind, a.Size)
	return nil
}
