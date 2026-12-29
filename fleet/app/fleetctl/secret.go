package fleetctl

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// secretCmd is `fleetctl secret`. put, ls, grant, revoke, rm and audit are
// the full scope's; exec is an agent's, for a secret it is granted, and the
// only way a value leaves fleetd: into a command's environment. Nothing here
// prints a value or writes one to disk.
func secretCmd(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleetctl secret put|ls|grant|revoke|rm|audit|exec … (fleetctl help)")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "put":
		var file string
		var allowShort bool
		_, pos, err := flags("secret put", args, func(fs *flag.FlagSet) {
			fs.StringVar(&file, "file", "", "")
			fs.BoolVar(&allowShort, "allow-short", false, "")
		})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "secret put <name> [--file <path>] [--allow-short]   (the value from stdin, or the file)"); err != nil {
			return err
		}
		value, err := secretValue(file, os.Stdin)
		if err != nil {
			return err
		}
		return post("/v1/secrets", map[string]any{"name": pos[0], "value": value, "allow_short": allowShort})

	case "ls":
		var asJSON bool
		if _, _, err := flags("secret ls", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") }); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var out []ledger.SecretInfo
		if err := c.Do("GET", "/v1/secrets", nil, &out); err != nil {
			return err
		}
		if asJSON {
			return printJSON(out)
		}
		return secretTable(os.Stdout, out, time.Now())

	case "grant", "revoke":
		var task, agent, project, ttl string
		var yes bool
		from := sessionName()
		_, pos, err := flags("secret "+sub, args, func(fs *flag.FlagSet) {
			fs.StringVar(&task, "task", "", "")
			fs.StringVar(&agent, "agent", "", "")
			fs.StringVar(&project, "project", "", "")
			if sub == "grant" {
				fs.StringVar(&ttl, "ttl", "", "")
				fs.StringVar(&from, "from", from, "")
				fs.BoolVar(&yes, "yes", false, "")
			}
		})
		if err != nil {
			return err
		}
		use := "secret revoke <name> --task T | --agent A | --project P"
		if sub == "grant" {
			use = "secret grant <name> --task T | --agent A | --project P [--ttl 2h] [--yes] [--from me]"
		}
		if err := need(pos, 1, use); err != nil {
			return err
		}
		if n := btoi(task != "") + btoi(agent != "") + btoi(project != ""); n != 1 {
			return fmt.Errorf("usage: fleetctl %s", use)
		}
		body := map[string]any{"task": task, "agent": agent, "project": project}
		if ttl != "" {
			body["ttl"] = ttl
		}
		if sub == "grant" {
			body["from"] = from
			if yes {
				body["yes"] = true
			}
		}
		return post("/v1/secrets/"+url.PathEscape(pos[0])+"/"+sub, body)

	case "rm":
		_, pos, err := flags("secret rm", args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "secret rm <name>"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		if err := c.Do("DELETE", "/v1/secrets/"+url.PathEscape(pos[0]), nil, nil); err != nil {
			return err
		}
		fmt.Println("ok")
		return nil

	case "audit":
		var name, since string
		var asJSON bool
		if _, _, err := flags("secret audit", args, func(fs *flag.FlagSet) {
			fs.StringVar(&name, "name", "", "")
			fs.StringVar(&since, "since", "24h", "")
			fs.BoolVar(&asJSON, "json", false, "")
		}); err != nil {
			return err
		}
		d, err := time.ParseDuration(since)
		if err != nil || d <= 0 {
			return fmt.Errorf("--since %q: want a duration like 24h", since)
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		q := url.Values{"since": {time.Now().Add(-d).UTC().Format(time.RFC3339)}}
		if name != "" {
			q.Set("name", name)
		}
		var out []ledger.Release
		if err := c.Do("GET", "/v1/secrets/audit?"+q.Encode(), nil, &out); err != nil {
			return err
		}
		if asJSON {
			return printJSON(out)
		}
		return auditTable(os.Stdout, out)

	case "exec":
		pairs, argv, err := execArgs(args)
		if err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		env := os.Environ()
		for _, p := range pairs {
			v, err := readSecret(c, p.secret)
			if err != nil {
				return err
			}
			if bytes.IndexByte(v, 0) >= 0 {
				return fmt.Errorf("secret %s holds a NUL byte, which no environment variable can: ask for it to be stored base64", p.secret)
			}
			env = append(env, p.env+"="+string(v))
		}
		return runWithEnv(argv, env)

	case "get":
		return errors.New("fleetctl secret get is gone (--to and --print with it): a secret reaches a command only in its environment, " +
			"fleetctl secret exec NAME=<secret> -- <cmd> [args]")
	}
	return fmt.Errorf("fleetctl secret %s: no such command (put, ls, grant, revoke, rm, audit, exec)", sub)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// secretValue is a put's value: the file's bytes as they are, or stdin's
// without the one line end that echo or a heredoc adds (keep an SSH key's
// in its file: --file). Typed at a terminal, it is not echoed.
func secretValue(file string, stdin *os.File) ([]byte, error) {
	if file != "" {
		return os.ReadFile(file)
	}
	var v []byte
	var err error
	if term.IsTerminal(int(stdin.Fd())) {
		fmt.Fprint(os.Stderr, "value (not echoed): ")
		v, err = term.ReadPassword(int(stdin.Fd()))
		fmt.Fprintln(os.Stderr)
	} else {
		v, err = io.ReadAll(io.LimitReader(stdin, 1<<20))
	}
	if err != nil {
		return nil, err
	}
	v = bytes.TrimSuffix(v, []byte("\n"))
	v = bytes.TrimSuffix(v, []byte("\r"))
	if len(v) == 0 {
		return nil, fmt.Errorf("no value on stdin (pipe it in, or use --file)")
	}
	return v, nil
}

// readSecret asks fleetd for a granted secret, as this agent.
func readSecret(c *hosts.Conn, name string) ([]byte, error) {
	var out struct{ Value []byte }
	if err := c.Do("POST", "/v1/secrets/"+url.PathEscape(name)+"/read", nil, &out); err != nil {
		return nil, fmt.Errorf("secret %s: %w", name, err)
	}
	return out.Value, nil
}

type envSecret struct{ env, secret string }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// execArgs splits `NAME=secret… -- cmd args…`.
func execArgs(args []string) ([]envSecret, []string, error) {
	const use = "usage: fleetctl secret exec NAME=<secret>… -- <cmd> [args…]"
	i := 0
	for i < len(args) && args[i] != "--" {
		i++
	}
	if i == 0 || i >= len(args)-1 {
		return nil, nil, errors.New(use)
	}
	var pairs []envSecret
	for _, a := range args[:i] {
		env, secret, ok := strings.Cut(a, "=")
		if !ok || !envName.MatchString(env) || secret == "" {
			return nil, nil, fmt.Errorf("%q: want NAME=<secret>; %s", a, use)
		}
		pairs = append(pairs, envSecret{env, secret})
	}
	return pairs, args[i+1:], nil
}

// runWithEnv runs a command with its own stdio and the given environment,
// and ends with its exit code.
func runWithEnv(argv, env []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitCode{ee.ExitCode()}
	}
	return err
}

// secretTable is `secret ls`: names, grants and last reads.
func secretTable(out io.Writer, ss []ledger.SecretInfo, now time.Time) error {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tUPDATED\tGRANTS\tLAST READ")
	for _, s := range ss {
		var gs []string
		for _, g := range s.Grants {
			who := "agent " + g.Agent
			switch {
			case g.Task != "":
				who = "task " + g.Task
			case g.Project != "":
				who = "project " + g.Project
			}
			if !g.Expires.IsZero() {
				who += " (" + g.Expires.Sub(now).Round(time.Minute).String() + " left)"
			}
			gs = append(gs, who)
		}
		grants := strings.Join(gs, ", ")
		if grants == "" {
			grants = "-"
		}
		read := "-"
		if !s.ReadAt.IsZero() {
			read = clock(s.ReadAt) + " " + s.ReadAgent
			if s.ReadTask != "" {
				read += " (" + s.ReadTask + ")"
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Name, clock(s.Updated), grants, read)
	}
	return w.Flush()
}

// auditTable is `secret audit`: who was released which secret, for what.
func auditTable(out io.Writer, rs []ledger.Release) error {
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "WHEN\tSECRET\tAGENT\tVIA\tTASK\tPROJECT\tJOB")
	for _, r := range rs {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.At.Local().Format("2006-01-02 15:04:05"), r.Secret, r.Agent, r.Via,
			dash(r.Task), dash(r.Project), dash(r.Job))
	}
	return w.Flush()
}
