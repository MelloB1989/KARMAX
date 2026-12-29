// Package deskwords is the commands on the sessions of all saved hosts: bare
// words in fleetdesk, and under fleetctl sessions. A session is
// <host>/<session>; the host may be left out where only one can be meant.
package deskwords

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/ttylink"
)

// Words is the commands Run knows.
var Words = []string{"ls", "new", "attach", "peek", "tell", "stop", "archive"}

// Env is what the program that has the commands gives them.
type Env struct {
	Prog string // the words before a command, as a person types them
	From string // who tell writes as
	In   io.Reader
	Out  io.Writer
	Err  io.Writer
}

const (
	lookFor = 10 * time.Second // the longest that a list waits for one host
	tellFor = 3 * time.Minute  // a fleetd may start a relay, or wait for a session that restarts
)

// Usage is the commands' lines, for prog.
func Usage(prog string) string {
	return strings.ReplaceAll(`  PROG ls [--host <h>] [--json]
  PROG new <folder> [--host <h>] [--name <n>] [--branch <b>] [--command <c> | --shell]
  PROG new --resume <host>/<session>
        bring an archived session back
  PROG attach <host>/<session> [--force]
        this terminal in it; Ctrl-] leaves, --force takes the keyboard
  PROG peek <host>/<session> [--lines <n>]
  PROG tell <host>/<session> "<text>"
  PROG stop <host>/<session>
        end it
  PROG archive [<host>/<session>]
        end it, and note here how to bring it back; alone: what is noted
`, "PROG", prog)
}

type words struct {
	Env
	b *hosts.Book
}

// Run is one command.
func Run(ctx context.Context, b *hosts.Book, e Env, args []string) error {
	w := &words{e, b}
	if len(args) == 0 {
		return w.ls(ctx, nil)
	}
	do := map[string]func(context.Context, []string) error{"ls": w.ls, "new": w.create, "attach": w.attach, "peek": w.peek,
		"tell": w.tell, "stop": w.stop, "archive": w.archive}[args[0]]
	if do == nil {
		return fmt.Errorf("no command %q: want %s", hosts.Plain(args[0]), strings.Join(Words, ", "))
	}
	return do(ctx, args[1:])
}

// anyWords has parse take any number of words.
const anyWords = -1 << 10

// parse reads flags wherever they stand, and wants n words besides; below
// zero, at least that many.
func (w *words) parse(word string, args []string, n int, set func(fs *flag.FlagSet)) ([]string, error) {
	fs := flag.NewFlagSet(word, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	set(fs)
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, fmt.Errorf("%s: %w\n%s", word, err, Usage(w.Prog))
		}
		ended := len(args) > len(fs.Args()) && args[len(args)-len(fs.Args())-1] == "--"
		if args = fs.Args(); ended {
			pos = append(pos, args...)
			break
		}
		if len(args) > 0 {
			pos, args = append(pos, args[0]), args[1:]
		}
	}
	if n >= 0 && len(pos) != n || n < 0 && n != anyWords && len(pos) < -n {
		return nil, fmt.Errorf("%s does not take these words\n%s", word, Usage(w.Prog))
	}
	return pos, nil
}

func none(*flag.FlagSet) {}

// listed is a host's answer to a list.
type listed struct {
	hosts.Status
	desk *fleetapi.DeskList
}

// why is what keeps the host's list away.
func (l listed) why() string {
	s := string(l.State)
	if l.State == hosts.StateNeedsSwitch {
		s = "on another tailnet"
	}
	if l.Why != "" {
		s += ": " + hosts.Plain(l.Why)
	}
	return s
}

// ask asks each of hs for its sessions, all at once.
func (w *words) ask(ctx context.Context, hs []hosts.Host, lines int) []listed {
	out := make([]listed, len(hs))
	var wg sync.WaitGroup
	for i, h := range hs {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, lookFor)
			defer cancel()
			l := listed{Status: w.b.Check(ctx, h.ID)}
			l.Host = h
			if l.State == hosts.StateUp && l.Why == "" {
				cl, err := w.b.Client(h.ID)
				if err == nil {
					l.desk, err = cl.Desk(ctx, lines)
				}
				if err != nil {
					l.State, l.Why = hosts.StateOff, err.Error()
				}
			}
			out[i] = l
		})
	}
	wg.Wait()
	return out
}

func (w *words) all() ([]hosts.Host, error) {
	hs := w.b.List()
	if len(hs) == 0 {
		return nil, fmt.Errorf("no hosts are saved: %s hosts add <address>", hosts.Program)
	}
	return hs, nil
}

// target is a session of a host.
type target struct {
	h  hosts.Host
	cl fleetapi.Client
	s  fleetapi.DeskSession
}

func (t target) String() string { return t.h.Name + "/" + t.s.Name }

// find is the session that name says. Without a host, every host is asked,
// and one that does not answer may have a session of that name too: then the
// host has to be named.
func (w *words) find(ctx context.Context, name string, lines int) (target, error) {
	hs, err := w.all()
	if err != nil {
		return target{}, err
	}
	host, session, named := strings.Cut(name, "/")
	if named {
		h, err := w.b.Find(host)
		if err != nil {
			return target{}, err
		}
		hs = []hosts.Host{h}
	} else {
		session = name
	}
	if session == "" {
		return target{}, errors.New("no session is named: want <host>/<session>")
	}
	var got []target
	var away, elsewhere []string
	for _, l := range w.ask(ctx, hs, lines) {
		if l.desk == nil {
			if named {
				return target{}, fmt.Errorf("%s is %s", l.Name, l.why())
			}
			if l.State == hosts.StateNeedsSwitch {
				elsewhere = append(elsewhere, l.Name) // no word reaches it from here, so it is not the one meant
			} else {
				away = append(away, l.Name)
			}
			continue
		}
		s, ok, err := pick(l.desk.Sessions, session)
		if err != nil {
			return target{}, fmt.Errorf("%s: %w", l.Name, err)
		}
		if ok {
			got = append(got, target{h: l.Host, s: s})
		}
	}
	switch {
	case len(got) > 1:
		var at []string
		for _, t := range got {
			at = append(at, t.String())
		}
		return target{}, fmt.Errorf("%s is on several hosts: say which, %s", hosts.Plain(session), strings.Join(at, " or "))
	case len(away) > 0:
		return target{}, fmt.Errorf("%s did not answer and may have a %s too: say the host, <host>/%s", strings.Join(away, ", "), hosts.Plain(session), hosts.Plain(session))
	case len(got) == 0 && len(elsewhere) > 0:
		return target{}, fmt.Errorf("no session %s here; %s not asked: on another tailnet", hosts.Plain(name), strings.Join(elsewhere, ", "))
	case len(got) == 0:
		return target{}, fmt.Errorf("no session %s (%s ls lists them)", hosts.Plain(name), w.Prog)
	}
	t := got[0]
	t.cl, err = w.b.Client(t.h.ID)
	return t, err
}

// pick is the session of that name, or of that label when only one has it.
func pick(ss []fleetapi.DeskSession, name string) (fleetapi.DeskSession, bool, error) {
	var labelled []fleetapi.DeskSession
	for _, s := range ss {
		if s.Name == name {
			return s, true, nil
		}
		if s.Label != "" && strings.EqualFold(s.Label, name) {
			labelled = append(labelled, s)
		}
	}
	switch len(labelled) {
	case 0:
		return fleetapi.DeskSession{}, false, nil
	case 1:
		return labelled[0], true, nil
	}
	return fleetapi.DeskSession{}, false, fmt.Errorf("%d sessions show the name %s: use the name in the first column of ls", len(labelled), hosts.Plain(name))
}

// ---- ls and peek ----

func (w *words) ls(ctx context.Context, args []string) error {
	var host string
	var asJSON bool
	if _, err := w.parse("ls", args, 0, func(fs *flag.FlagSet) {
		fs.StringVar(&host, "host", "", "")
		fs.BoolVar(&asJSON, "json", false, "")
	}); err != nil {
		return err
	}
	hs, err := w.all()
	if err != nil {
		return err
	}
	if host != "" {
		h, err := w.b.Find(host)
		if err != nil {
			return err
		}
		hs = []hosts.Host{h}
	}
	ls := w.ask(ctx, hs, 0)
	if asJSON {
		type row struct {
			ID       string                 `json:"id"`
			Host     string                 `json:"host"`
			State    hosts.State            `json:"state"`
			Why      string                 `json:"why,omitempty"`
			Sessions []fleetapi.DeskSession `json:"sessions"`
		}
		rows := make([]row, len(ls))
		for i, l := range ls {
			rows[i] = row{ID: l.ID, Host: l.Name, State: l.State, Why: hosts.Plain(l.Why), Sessions: []fleetapi.DeskSession{}}
			if l.desk != nil {
				rows[i].Sessions = append(rows[i].Sessions, l.desk.Sessions...)
			}
		}
		return json.NewEncoder(w.Out).Encode(rows)
	}
	tw := tabwriter.NewWriter(w.Out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tSTATE\tFOLDER\tON")
	var notes []string
	for _, l := range ls {
		switch {
		case l.desk == nil:
			notes = append(notes, l.Name+" is "+l.why())
		case len(l.desk.Sessions) == 0:
			notes = append(notes, l.Name+" has no sessions")
		default:
			for _, s := range l.desk.Sessions {
				on := s.Title
				if s.Label != "" {
					on = strings.TrimSuffix(s.Label+" · "+s.Title, " · ")
				}
				if on = ansi.Truncate(on, 60, "…"); on == "" {
					on = "-"
				}
				fmt.Fprintf(tw, "%s/%s\t%s\t%s\t%s\n", l.Name, s.Name, state(s), s.Dir, on)
			}
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintln(w.Out, n)
	}
	return nil
}

func state(s fleetapi.DeskSession) string {
	switch {
	case !s.Running:
		return "ended"
	case s.Status != "":
		return fleetapi.StatusLabel(s.Status)
	case s.Run == fleetapi.RunShell || s.Run == "" && s.Command == fleetapi.RunShell:
		return "shell"
	}
	return "running"
}

func (w *words) peek(ctx context.Context, args []string) error {
	lines := 40
	pos, err := w.parse("peek", args, 1, func(fs *flag.FlagSet) { fs.IntVar(&lines, "lines", lines, "") })
	if err != nil {
		return err
	}
	t, err := w.find(ctx, pos[0], max(lines, 1))
	if err != nil {
		return err
	}
	if t.s.Error != "" {
		return fmt.Errorf("%s: %s", t, t.s.Error)
	}
	for _, l := range strings.Split(strings.TrimRight(ansi.Strip(t.s.Text), "\n"), "\n") {
		if _, err := fmt.Fprintln(w.Out, hosts.Plain(l)); err != nil {
			return err
		}
	}
	return nil
}

// ---- new ----

func (w *words) create(ctx context.Context, args []string) error {
	var host, name, branch, command, resume string
	var shell bool
	pos, err := w.parse("new", args, anyWords, func(fs *flag.FlagSet) {
		fs.StringVar(&host, "host", "", "")
		fs.StringVar(&name, "name", "", "")
		fs.StringVar(&branch, "branch", "", "")
		fs.StringVar(&command, "command", "", "")
		fs.BoolVar(&shell, "shell", false, "")
		fs.StringVar(&resume, "resume", "", "")
	})
	if resume != "" {
		if len(pos) > 0 || host != "" || name != "" || branch != "" || command != "" || shell {
			return errors.New("new --resume takes the archived session alone: its host, folder and name are noted")
		}
		return w.resume(ctx, resume)
	}
	if err == nil && (len(pos) != 1 || shell && command != "") {
		err = fmt.Errorf("new wants one folder, and --command or --shell, not both\n%s", Usage(w.Prog))
	}
	if err != nil {
		return err
	}
	hs, err := w.all()
	if err != nil {
		return err
	}
	h := hs[0]
	if host != "" {
		if h, err = w.b.Find(host); err != nil {
			return err
		}
	} else if len(hs) > 1 {
		return fmt.Errorf("say on which host: --host %s", names(hs))
	}
	if shell {
		command = fleetapi.RunShell
	} else if command == "" {
		command = "claude"
	}
	cl, err := w.b.Client(h.ID)
	if err != nil {
		return err
	}
	s, err := cl.DeskCreate(ctx, fleetapi.DeskCreate{Name: name, Dir: pos[0], Command: command, Branch: branch})
	if err != nil {
		return fmt.Errorf("%s: %w", h.Name, err)
	}
	return w.started(h, s)
}

func (w *words) started(h hosts.Host, s *fleetapi.DeskSession) error {
	if s == nil {
		return fmt.Errorf("%s made no session", h.Name)
	}
	_, err := fmt.Fprintf(w.Out, "started %s/%s in %s; %s attach %s/%s\n", h.Name, s.Name, s.Dir, w.Prog, h.Name, s.Name)
	return err
}

func names(hs []hosts.Host) string {
	var out []string
	for _, h := range hs {
		out = append(out, h.Name)
	}
	return strings.Join(out, " or ")
}

// ---- attach, tell, stop ----

func (w *words) attach(ctx context.Context, args []string) error {
	var force bool
	pos, err := w.parse("attach", args, 1, func(fs *flag.FlagSet) { fs.BoolVar(&force, "force", false, "") })
	if err != nil {
		return err
	}
	t, err := w.find(ctx, pos[0], 0)
	if err != nil {
		return err
	}
	if !t.s.Running {
		return fmt.Errorf("%s has ended", t)
	}
	c, err := w.b.Conn(t.h.ID)
	if err != nil {
		return err
	}
	return ttylink.Attach(c, ttylink.Session{Worker: fleetapi.DeskWorker(t.s.Name), Mode: fleetapi.TermType, Force: force, Name: t.String(),
		Held: fmt.Sprintf("take it with %s attach %s --force", w.Prog, t)},
		fmt.Sprintf("%s · Ctrl-] to go back", t), w.In, w.Out, w.Err)
}

// doer is the part of a host's client that takes any route.
type doer interface {
	Do(ctx context.Context, method, path string, in, out any, timeout time.Duration) error
}

func (w *words) tell(ctx context.Context, args []string) error {
	pos, err := w.parse("tell", args, -2, func(fs *flag.FlagSet) { fs.StringVar(&w.From, "from", w.From, "") })
	if err != nil {
		return err
	}
	text := strings.Join(pos[1:], " ")
	if strings.TrimSpace(text) == "" {
		return errors.New("there is nothing to tell")
	}
	t, err := w.find(ctx, pos[0], 0)
	if err != nil {
		return err
	}
	cl, ok := t.cl.(doer)
	if !ok {
		return fmt.Errorf("%s takes no messages", t.h.Name)
	}
	var told fleetapi.DeskTold
	path := fleetapi.PathDesk + "/" + url.PathEscape(t.s.Name) + fleetapi.PathDeskTell
	if err := cl.Do(ctx, http.MethodPost, path, fleetapi.DeskTell{From: w.From, Text: text}, &told, tellFor); err != nil {
		return fmt.Errorf("%s: %w", t, err)
	}
	if told.Warning != "" {
		fmt.Fprintln(w.Err, "warning: "+hosts.Plain(told.Warning))
	}
	_, err = fmt.Fprintf(w.Out, "told %s\n", t)
	return err
}

func (w *words) stop(ctx context.Context, args []string) error {
	pos, err := w.parse("stop", args, 1, none)
	if err != nil {
		return err
	}
	t, err := w.find(ctx, pos[0], 0)
	if err != nil {
		return err
	}
	if err := t.cl.DeskEnd(ctx, t.s.Name); err != nil {
		return fmt.Errorf("%s: %w", t, err)
	}
	_, err = fmt.Fprintf(w.Out, "stopped %s\n", t)
	return err
}

// ---- archive ----

func (w *words) archive(ctx context.Context, args []string) error {
	pos, err := w.parse("archive", args, anyWords, none)
	if err != nil {
		return err
	}
	switch len(pos) {
	case 0:
		return w.archived()
	case 1:
	default:
		return fmt.Errorf("archive takes one session\n%s", Usage(w.Prog))
	}
	t, err := w.find(ctx, pos[0], 0)
	if err != nil {
		return err
	}
	if !claudeID.MatchString(t.s.Claude) {
		return fmt.Errorf("%s has no Claude Code session to bring back: %s stop %s ends it", t, w.Prog, t)
	}
	n := note{Name: t.s.Name, Label: t.s.Label, Dir: t.s.Dir, Command: t.s.Command, Claude: t.s.Claude, At: time.Now().UTC().Truncate(time.Second)}
	if err := w.keep(t.h.ID, func(ns []note) []note { return append(without(ns, n.Claude), n) }); err != nil {
		return fmt.Errorf("%s goes on, for the note could not be written: %w", t, err)
	}
	// Noted first: a session ended with no note would be lost.
	if err := t.cl.DeskEnd(ctx, t.s.Name); err != nil {
		return fmt.Errorf("%s is noted, but it is not known to have ended: %w", t, err)
	}
	_, err = fmt.Fprintf(w.Out, "archived %s; %s new --resume %s brings it back\n", t, w.Prog, t)
	return err
}

func (w *words) archived() error {
	hs, err := w.all()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w.Out, 0, 2, 2, ' ', 0)
	n := 0
	for _, h := range hs {
		ns, err := w.notes(h.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
		for _, x := range ns {
			n++
			fmt.Fprintf(tw, "%s/%s\t%s\t%s\n", h.Name, hosts.Plain(x.Name), x.At.Local().Format("2 Jan 15:04"), hosts.Plain(x.Dir))
		}
	}
	if n == 0 {
		_, err := fmt.Fprintln(w.Out, "nothing is archived from here")
		return err
	}
	return tw.Flush()
}

// resume starts an archived session again.
func (w *words) resume(ctx context.Context, name string) error {
	hs, err := w.all()
	if err != nil {
		return err
	}
	host, session, named := strings.Cut(name, "/")
	if !named {
		session = name
	} else {
		h, err := w.b.Find(host)
		if err != nil {
			return err
		}
		hs = []hosts.Host{h}
	}
	type kept struct {
		h hosts.Host
		n note
	}
	var got []kept
	var at []string
	for _, h := range hs {
		ns, err := w.notes(h.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
		// the latest of that name: a name is used again
		for _, n := range slices.Backward(ns) {
			if n.Name == session || n.Claude == session {
				got, at = append(got, kept{h, n}), append(at, h.Name+"/"+n.Name)
				break
			}
		}
	}
	switch len(got) {
	case 0:
		return fmt.Errorf("no archived session %s is noted here (%s archive lists them)", hosts.Plain(name), w.Prog)
	case 1:
	default:
		return fmt.Errorf("%s is archived on several hosts: say which, %s", hosts.Plain(session), strings.Join(at, " or "))
	}
	h, n := got[0].h, got[0].n
	if !claudeID.MatchString(n.Claude) {
		return fmt.Errorf("the note of %s/%s is not whole", h.Name, hosts.Plain(n.Name))
	}
	l := w.ask(ctx, []hosts.Host{h}, 0)[0]
	if l.desk == nil {
		return fmt.Errorf("%s is %s", h.Name, l.why())
	}
	for _, s := range l.desk.Sessions { // two of one conversation would write over each other
		if s.Claude == n.Claude && s.Running {
			return fmt.Errorf("it runs already, as %s/%s", h.Name, s.Name)
		}
	}
	cl, err := w.b.Client(h.ID)
	if err != nil {
		return err
	}
	s, err := cl.DeskCreate(ctx, fleetapi.DeskCreate{Name: n.Name, Dir: n.Dir, Label: n.Label, Command: resumeLine(n.Command, n.Claude)})
	if err != nil {
		return fmt.Errorf("%s: %w", h.Name, err)
	}
	if err := w.keep(h.ID, func(ns []note) []note { return without(ns, n.Claude) }); err != nil {
		fmt.Fprintln(w.Err, "warning: its note stays: "+err.Error())
	}
	return w.started(h, s)
}

// StdEnv is an Env on this process's own ends.
func StdEnv(prog, from string) Env {
	return Env{Prog: prog, From: from, In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
}
