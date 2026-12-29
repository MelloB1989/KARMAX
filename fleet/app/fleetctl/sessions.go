package fleetctl

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/deskwords"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// sessionsCmd is `fleetctl sessions`: the operator's own Claude Code sessions
// on fleetd's machine (the desk), what each is working on, and a word to one.
//
//	fleetctl sessions [--json]                       the sessions and their work; a lead's, its project
//	fleetctl sessions peek <name> [--lines N]        a session's screen now
//	fleetctl sessions tell <name> "<text>" [--from]  a message to its Claude Code
//
// With several hosts saved ls, peek and tell are over all of them, as new,
// attach, stop and archive always are: a session is <host>/<session> then
// (package deskwords).
func sessionsCmd(args []string) error {
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	if overHosts(sub, args) {
		b, err := hosts.Open("")
		if err != nil {
			return err
		}
		return deskwords.Run(context.Background(), b, deskwords.StdEnv("fleetctl sessions", sessionName()), append([]string{sub}, args...))
	}
	switch sub {
	case "", "ls", "list":
		var asJSON bool
		if _, _, err := flags("sessions", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") }); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var l fleetapi.DeskList
		if err := c.Do("GET", fleetapi.PathDesk, nil, &l); err != nil {
			return err
		}
		leads := deskLeads(c)
		if asJSON {
			return json.NewEncoder(os.Stdout).Encode(withProjects(l, leads))
		}
		printSessions(os.Stdout, l, leads, time.Now())
		return nil
	case "peek":
		lines := 40
		_, pos, err := flags("sessions peek", args, func(fs *flag.FlagSet) { fs.IntVar(&lines, "lines", lines, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, "sessions peek <name> [--lines N]"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var l fleetapi.DeskList
		if err := c.Do("GET", fleetapi.PathDesk+"?lines="+strconv.Itoa(max(lines, 1)), nil, &l); err != nil {
			return err
		}
		s, err := pickSession(l, pos[0])
		if err != nil {
			return err
		}
		if s.Error != "" {
			return fmt.Errorf("%s: %s", s.Name, s.Error)
		}
		fmt.Println(strings.TrimRight(stripANSI(s.Text), "\n"))
		return nil
	case "tell":
		from := sessionName()
		_, pos, err := flags("sessions tell", args, func(fs *flag.FlagSet) { fs.StringVar(&from, "from", from, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 2, `sessions tell <name> "<text>" [--from NAME]`); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		c.Timeout = 3 * time.Minute // a relay starts a small session of its own, and retries a session that is restarting
		var told fleetapi.DeskTold
		body := fleetapi.DeskTell{From: from, Text: strings.Join(pos[1:], " ")}
		if err := c.Do("POST", fleetapi.PathDesk+"/"+url.PathEscape(pos[0])+fleetapi.PathDeskTell, body, &told); err != nil {
			return err
		}
		if told.Warning != "" {
			fmt.Fprintln(os.Stderr, "warning: "+told.Warning)
			fmt.Printf("told %s\n", pos[0])
			return nil
		}
		fmt.Printf("told %s; it answers %s with `fleetctl tell %s \"<text>\"`\n", pos[0], from, from)
		return nil
	}
	return fmt.Errorf("usage: fleetctl sessions [--json]\n%s", deskwords.Usage("fleetctl sessions"))
}

// overHosts: the word is one over all saved hosts. ls, peek and tell are
// that only where several are saved, or where a host is named.
func overHosts(sub string, args []string) bool {
	switch sub {
	case "new", "attach", "stop", "archive":
		return true
	case "ls", "peek", "tell":
		if severalHosts() != nil {
			return true
		}
		return sub == "ls" && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(strings.TrimLeft(a, "-"), "host") })
	}
	return false
}

// pickSession is the session called name: by its name, or by a label only
// one has.
func pickSession(l fleetapi.DeskList, name string) (fleetapi.DeskSession, error) {
	var labelled []fleetapi.DeskSession
	for _, s := range l.Sessions {
		if s.Name == name {
			return s, nil
		}
		if s.Label != "" && strings.EqualFold(s.Label, name) {
			labelled = append(labelled, s)
		}
	}
	switch len(labelled) {
	case 1:
		return labelled[0], nil
	case 0:
		return fleetapi.DeskSession{}, fmt.Errorf("no session named %s (fleetctl sessions lists them)", name)
	}
	return fleetapi.DeskSession{}, fmt.Errorf("%d sessions are labelled %s: name one of them", len(labelled), name)
}

// deskLeads is each project lead's session → its project; nil from a fleetd
// without projects (or a caller not let see them).
func deskLeads(c *hosts.Conn) map[string]string {
	var ps []fleetapi.ProjectSummary
	pc := *c
	pc.Timeout = 5 * time.Second // the list is the desk's; the projects only mark it
	if pc.Do("GET", fleetapi.PathProjects, nil, &ps) != nil {
		return nil
	}
	out := map[string]string{}
	for _, p := range ps {
		if _, ok := out[p.Lead]; p.Lead != "" && p.ID != "" && !ok {
			out[p.Lead] = p.ID
		}
	}
	return out
}

// deskJSON is the desk as --json prints it: fleetd's list, a lead's session
// with its project.
type deskJSON struct {
	fleetapi.DeskList
	Sessions []sessionJSON `json:"sessions"`
}

type sessionJSON struct {
	fleetapi.DeskSession
	Project string `json:"project,omitempty"` // the project it leads
}

func withProjects(l fleetapi.DeskList, leads map[string]string) deskJSON {
	out := deskJSON{DeskList: l}
	if l.Sessions != nil {
		out.Sessions = make([]sessionJSON, 0, len(l.Sessions))
	}
	for _, s := range l.Sessions {
		out.Sessions = append(out.Sessions, sessionJSON{DeskSession: s, Project: leads[s.Name]})
	}
	return out
}

// printSessions is the desk as a table: one line a session, what it is on
// and whether it waits for someone; a lead's with its project.
func printSessions(w io.Writer, l fleetapi.DeskList, leads map[string]string, now time.Time) {
	if len(l.Sessions) == 0 {
		fmt.Fprintf(w, "no sessions are open on %s\n", l.Host)
		return
	}
	spaces := map[string]string{}
	for _, ws := range l.Workspaces {
		spaces[ws.ID] = ws.Name
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tWORKSPACE\tSTATE\tWHERE\tWORKING ON\tNEEDS")
	for _, s := range l.Sessions {
		name := s.Name
		if s.Label != "" {
			name += " (" + s.Label + ")"
		}
		if p := leads[s.Name]; p != "" {
			name += " [lead of " + p + "]"
		}
		state := fleetapi.StatusLabel(s.Status)
		switch {
		case !s.Running:
			state = "stopped"
		case state == "" && (s.Run == fleetapi.RunShell || s.Run == "" && isShell(s.Command)):
			state = "shell"
		case state == "" && s.Run != "" && s.Run != "claude":
			state = "running " + s.Run
		case state == "":
			state = "starting"
		}
		where := s.Cwd
		if where == "" {
			where = s.Dir
		}
		if s.Branch != "" {
			where += " @" + s.Branch
		}
		needs := "-"
		// A session in a turn is not waiting on anyone, whatever it last asked.
		if n := s.Note; n != nil && n.Kind == fleetapi.NoteNeeds && s.Status != fleetapi.StatusWorking {
			needs = clipText(n.Text, 60) + " (" + shortAge(now.Sub(n.At)) + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", name, dash(spaces[s.Workspace]), state, where, dash(clipText(s.Title, 60)), needs)
	}
	tw.Flush()
	fmt.Fprintf(w, "On %s. `fleetctl sessions peek <name>` shows a session's screen; `fleetctl sessions tell <name> \"<text>\"` messages its Claude Code.\n", l.Host)
}

func isShell(cmd string) bool { return cmd == "shell" || cmd == "" }

// ansi is a terminal's colour and cursor sequences: a screen is read as text here.
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)

func stripANSI(s string) string { return ansi.ReplaceAllString(s, "") }

func clipText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func shortAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
