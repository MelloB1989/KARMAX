package fleetctl

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"unicode"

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
		if err := mayTrust(sessionName(), term.IsTerminal(int(os.Stdin.Fd()))); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var shown fleetapi.RepoConfig
		if err := c.Do("GET", fleetapi.PathRepoConfig+"?repo="+url.QueryEscape(pos[0]), nil, &shown); err != nil {
			return err
		}
		if err := confirmTrust(pos[0], shown, os.Stdin, os.Stderr); err != nil {
			return err
		}
		var st fleetapi.RepoState
		if err := c.Do("POST", fleetapi.PathRepoTrust, fleetapi.RepoTrustRequest{Repo: pos[0], From: "operator", Digest: shown.Digest}, &st); err != nil {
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
		if err := c.Do("GET", fleetapi.PathRepos, nil, &out); err != nil {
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

// mayTrust lets only the operator, at a terminal, trust a repo: not an
// agent or a lead (each has a session name).
func mayTrust(session string, tty bool) error {
	if session != "operator" {
		return fmt.Errorf("repo trust is the operator's own, not %s's: run it yourself, outside any agent or Claude session", session)
	}
	if !tty {
		return fmt.Errorf("repo trust asks at a terminal: run it in one")
	}
	return nil
}

// confirmTrust shows every key of the repo's config, and trusts it only once
// the operator types its name; fleetd refuses it if it changed meanwhile.
func confirmTrust(repo string, shown fleetapi.RepoConfig, in io.Reader, out io.Writer) error {
	fmt.Fprintf(out, "fleetd will run git in %s with this config (url and credential values hashed):\n", repo)
	for _, k := range shown.Keys {
		fmt.Fprintf(out, "  %s\n", printable(k))
	}
	fmt.Fprintf(out, "Url rewrites and git-lfs's filter included. Type the repo's name to trust it: ")
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(line) != repo {
		return fmt.Errorf("not trusted: the name typed was not %s", repo)
	}
	return nil
}

// printable is s with every rune a terminal would act on escaped, so that no
// key can hide another.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "\\x{%x}", r)
		}
	}
	return b.String()
}
