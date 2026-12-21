package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// repoCmd is `fleetctl repo`: the git gate's trust in each repo's config.
// trust is the operator's own, typed at a terminal; ls is the full scope's.
func repoCmd(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleetctl repo trust <repo> | repo ls [--json] (fleetctl help)")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "trust":
		_, pos, err := flags("repo trust", args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "repo trust <repo>   (a repo under the code root)"); err != nil {
			return err
		}
		if err := confirmTrust(pos[0], sessionName(), term.IsTerminal(int(os.Stdin.Fd())), os.Stdin, os.Stderr); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var st fleetapi.RepoState
		if err := c.do("POST", fleetapi.PathRepoTrust, fleetapi.RepoTrustRequest{Repo: pos[0], From: "operator"}, &st); err != nil {
			return err
		}
		fmt.Printf("%s: %s\n", st.Name, st.State)
		return nil

	case "ls":
		var asJSON bool
		if _, _, err := flags("repo ls", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") }); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var out []fleetapi.RepoState
		if err := c.do("GET", fleetapi.PathRepos, nil, &out); err != nil {
			return err
		}
		if asJSON {
			return printJSON(out)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "REPO\tSTATE\tTRUSTED\tWHY")
		for _, r := range out {
			at := "-"
			if !r.TrustedAt.IsZero() {
				at = r.TrustedAt.Local().Format("2006-01-02 15:04") + " by " + r.TrustedBy
			}
			why := r.Reason
			if r.Warn != "" {
				why = strings.TrimPrefix(why+"; "+r.Warn, "; ")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Name, r.State, at, why)
		}
		return w.Flush()
	}
	return fmt.Errorf("unknown repo command %q: trust or ls", sub)
}

// confirmTrust lets only the operator, at a terminal, trust a repo: not an
// agent or a lead (each has a session name), and only once they type its name.
func confirmTrust(repo, session string, tty bool, in io.Reader, out io.Writer) error {
	if session != "operator" {
		return fmt.Errorf("repo trust is the operator's own, not %s's: run it yourself, outside any agent or Claude session", session)
	}
	if !tty {
		return fmt.Errorf("repo trust asks at a terminal: run it in one")
	}
	fmt.Fprintf(out, "fleetd will run git in %s with its config as it is now, url rewrites and filters included.\nType the repo's name to trust it: ", repo)
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(line) != repo {
		return fmt.Errorf("not trusted: the name typed was not %s", repo)
	}
	return nil
}
