package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/spf13/cobra"
)

// karmax work: the record of live work (internal/work), over the daemon's API
// so that a command and the daemon can never disagree about who owns what.

// workActor is who a command acts for: the operator, unless --as or
// KARMAX_WORK_ACTOR names a machine session as "kind:session". KARMAX sets that
// variable for everything it starts, so where it is set, even to nothing, this
// is no terminal of the operator's and does not act for them.
func workActor(as string) (work.Actor, error) {
	env, machine := os.LookupEnv("KARMAX_WORK_ACTOR")
	if as == "" {
		as = strings.TrimSpace(env)
	}
	kind, session, _ := strings.Cut(as, ":")
	switch k := work.OwnerKind(kind); k {
	case "", work.Operator:
		if machine {
			return work.Actor{}, errors.New("KARMAX started this session, so it does not act for the operator; name yourself with --as kind:session")
		}
		return work.Actor{Kind: work.Operator, Session: session}, nil
	case work.Orchestrator, work.Loop, work.Task, work.Fleet:
		if session != "" {
			return work.Actor{Kind: k, Session: session}, nil
		}
	}
	return work.Actor{}, fmt.Errorf("--as %q: use operator, or orchestrator:<session>, loop:<run>, task:<id>, fleet:<id>", as)
}

// workCall sends one request and reads the answer into out. on is false when
// KARMAX says work items are off, which is said on w and is not an error.
func workCall(w io.Writer, path string, body, out any) (on bool, err error) {
	var got map[string]any
	if body == nil {
		got, err = apiGET("/api/work/" + path)
	} else {
		got, err = apiPOSTJSON("/api/work/"+path, body, time.Minute)
	}
	if err != nil {
		return false, err
	}
	if got["mode"] == string(work.Off) {
		fmt.Fprintln(w, "work items are off (KARMAX_WORK is not set)")
		return false, nil
	}
	b, err := json.Marshal(got)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, out)
}

func workOwner(o work.Owner) string {
	if o.Kind == "" {
		return "nobody"
	}
	s := string(o.Kind)
	if o.Kind != work.Operator && len(o.Sessions) > 0 {
		s += ":" + o.Sessions[0]
	}
	if o.Held {
		s += " (held)"
	}
	return s
}

func workLine(it work.Item) string {
	s := fmt.Sprintf("%s  %-8s %-24s %s", it.ID, it.Status, workOwner(it.Owner), it.Title)
	if it.WaitingFor != "" {
		s += "  [waiting for " + it.WaitingFor + "]"
	}
	return s
}

func workWhen(unix int64) string { return time.Unix(unix, 0).Local().Format("2006-01-02 15:04") }

func workCmd() *cobra.Command {
	var as, reason string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "work",
		Short: "See and steer live work: who is on what, and what is known about it",
	}
	cmd.PersistentFlags().StringVar(&as, "as", "", "act for a session, as kind:session (default: the operator, or $KARMAX_WORK_ACTOR)")
	cmd.PersistentFlags().StringVar(&reason, "reason", "", "why, when acting on an item someone else owns")
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, "print the answer as JSON")

	who := func() (work.Actor, error) {
		a, err := workActor(as)
		a.Reason = reason
		return a, err
	}
	// post sends a change and prints the item it left behind.
	post := func(c *cobra.Command, path string, body map[string]any) error {
		var out struct {
			Item work.Item `json:"item"`
		}
		on, err := workCall(c.OutOrStdout(), path, body, &out)
		if err != nil || !on {
			return err
		}
		if asJSON {
			return printJSON(out.Item)
		}
		fmt.Fprintln(c.OutOrStdout(), workLine(out.Item))
		return nil
	}
	sub := func(use, short string, args cobra.PositionalArgs, run func(*cobra.Command, []string) error) *cobra.Command {
		s := &cobra.Command{Use: use, Short: short, Args: args, RunE: run}
		cmd.AddCommand(s)
		return s
	}

	sub("status", "Whether work items are on, and how the copy to GitLoom is doing", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		var st work.Status
		on, err := workCall(c.OutOrStdout(), "status", nil, &st)
		if err != nil || !on {
			return err
		}
		if asJSON {
			return printJSON(st)
		}
		w := c.OutOrStdout()
		fmt.Fprintf(w, "mode %s, claims enforced: %v\n", st.Mode, st.Claims)
		if st.Degraded {
			fmt.Fprintln(w, "DEGRADED:", st.Reason)
		}
		fmt.Fprintf(w, "copy to GitLoom: %d waiting, %d refused\n", st.Pending, st.Quarantined)
		if st.OtherInstall != "" {
			fmt.Fprintf(w, "ANOTHER KARMAX KEEPS THIS RECORD (install %s); nothing is written here. To move it here, stop the other one and run: karmax work install take\n", st.OtherInstall)
		}
		if st.CopyWaits {
			fmt.Fprintln(w, "this GitLoom has no state table yet; asked again hourly")
		}
		if st.ComparePending {
			fmt.Fprintln(w, "comparison with GitLoom pending; changes are sent meanwhile")
		}
		if st.StuckSince != 0 {
			fmt.Fprintln(w, "failing since", workWhen(st.StuckSince))
		}
		for _, q := range st.Quarantine {
			fmt.Fprintln(w, "  refused", q)
		}
		return nil
	})

	var boundary, state, owner string
	var limit int
	list := sub("list", "List items, newest activity first", cobra.NoArgs, func(c *cobra.Command, _ []string) error {
		q := url.Values{}
		for k, v := range map[string]string{"boundary": boundary, "state": state, "owner": owner} {
			if v != "" {
				q.Set(k, v)
			}
		}
		q.Set("limit", fmt.Sprint(limit))
		var out struct {
			Items []work.Item `json:"items"`
		}
		on, err := workCall(c.OutOrStdout(), "items?"+q.Encode(), nil, &out)
		if err != nil || !on {
			return err
		}
		if asJSON {
			return printJSON(out.Items)
		}
		if len(out.Items) == 0 {
			fmt.Fprintln(c.OutOrStdout(), "nothing")
		}
		for _, it := range out.Items {
			fmt.Fprintln(c.OutOrStdout(), workLine(it))
		}
		return nil
	})
	list.Flags().StringVar(&boundary, "boundary", "", "only this company")
	list.Flags().StringVar(&state, "state", "", "live (default), all, or a list such as done,folded")
	list.Flags().StringVar(&owner, "owner", "", "operator, orchestrator, loop, task or fleet")
	list.Flags().IntVar(&limit, "limit", 50, "at most this many")

	sub("show <item>", "Show one item with its events and notes", cobra.ExactArgs(1), func(c *cobra.Command, a []string) error {
		var out struct {
			Item   work.Item        `json:"item"`
			Events []work.EventLine `json:"events"`
			Notes  []work.Note      `json:"notes"`
		}
		on, err := workCall(c.OutOrStdout(), "items/"+url.PathEscape(a[0]), nil, &out)
		if err != nil || !on {
			return err
		}
		if asJSON {
			return printJSON(out)
		}
		w, it := c.OutOrStdout(), out.Item
		fmt.Fprintln(w, workLine(it))
		fmt.Fprintf(w, "company %s, %s, %d events, epoch %d\n", it.Boundary, it.Kind, it.Count, it.Epoch)
		for _, f := range []struct{ name, v string }{{"joined into", it.JoinedInto}, {"next", it.NextStep}, {"outcome", it.Outcome}, {"summary", it.Summary}} {
			if f.v != "" {
				fmt.Fprintf(w, "%s: %s\n", f.name, f.v)
			}
		}
		for _, r := range it.Refs {
			fmt.Fprintf(w, "  ref   %s %s (%s)\n", r.Kind, r.Key, r.How)
		}
		for _, m := range it.OwnerMoves {
			what := "moved here with"
			if m.Lost() {
				what = "lost it when joined:"
			}
			fmt.Fprintf(w, "  owner %s %s %s (item %s, epoch %d)\n", workWhen(m.At), what, workOwner(m.Owner), m.Item, m.Epoch)
		}
		if e := it.Earlier; e.Count > 0 {
			fmt.Fprintf(w, "  owner and %d earlier owners, who lost it between %s and %s\n", e.Count, workWhen(e.From), workWhen(e.To))
		}
		for _, r := range it.Related {
			fmt.Fprintf(w, "  maybe the same as %s (%.2f)\n", r.Item, r.P)
		}
		for _, n := range out.Notes {
			fmt.Fprintf(w, "  note  %s %s: %s\n", workWhen(n.CreatedAt), n.By, n.Text)
		}
		for _, e := range out.Events {
			fmt.Fprintf(w, "  event %s %s [%s] %s\n", workWhen(e.At), e.EventID, e.How, e.What)
		}
		return nil
	})

	claim := func(c *cobra.Command, item string, by work.Actor) error {
		var out struct {
			work.Claimed
			workAsked
		}
		on, err := workCall(c.OutOrStdout(), "claim", map[string]any{"item": item, "by": by}, &out)
		if err != nil || !on {
			return err
		}
		if out.Asked != nil {
			return out.print(c.OutOrStdout(), asJSON)
		}
		if asJSON {
			return printJSON(out.Claimed)
		}
		fmt.Fprintln(c.OutOrStdout(), workLine(out.Item))
		if !out.Won {
			return fmt.Errorf("%s already has it", workOwner(out.Item.Owner))
		}
		if out.Previous != nil {
			fmt.Fprintln(c.OutOrStdout(), "taken over from", workOwner(*out.Previous))
		}
		return nil
	}
	sub("take <item>", "Ask the operator to take an item over; they approve it in their own chat", cobra.ExactArgs(1), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		if by.Kind != work.Operator {
			return fmt.Errorf("take is the operator's; a %s uses claim", by.Kind)
		}
		return claim(c, a[0], by)
	})
	sub("claim <item>", "Claim an item for the session named by --as", cobra.ExactArgs(1), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		return claim(c, a[0], by)
	})
	sub("give <item>", "Give an item back to the orchestrator", cobra.ExactArgs(1), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		return post(c, "release", map[string]any{"item": a[0], "by": by, "to": work.Actor{Kind: work.Orchestrator}})
	})
	sub("release <item>", "Let go of an item, leaving it with nobody", cobra.ExactArgs(1), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		return post(c, "release", map[string]any{"item": a[0], "by": by})
	})

	var ttl time.Duration
	note := sub("note <item> <text>", "Add a note to an item", cobra.MinimumNArgs(2), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		var out struct {
			Note work.Note `json:"note"`
		}
		on, err := workCall(c.OutOrStdout(), "note", map[string]any{"item": a[0], "text": strings.Join(a[1:], " "), "ttl_seconds": int64(ttl.Seconds()), "by": by}, &out)
		if err != nil || !on {
			return err
		}
		if asJSON {
			return printJSON(out.Note)
		}
		fmt.Fprintf(c.OutOrStdout(), "noted, until %s\n", workWhen(out.Note.ExpiresAt))
		return nil
	})
	note.Flags().DurationVar(&ttl, "for", 0, "how long it stays true, such as 48h (default 14 days)")

	var drop bool
	done := sub("done <item> <outcome>", "Record that an item is finished, and how", cobra.MinimumNArgs(2), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		return post(c, "done", map[string]any{"item": a[0], "outcome": strings.Join(a[1:], " "), "drop": drop, "by": by})
	})
	done.Flags().BoolVar(&drop, "drop", false, "nothing was owed: drop it, with the outcome as the reason")

	sub("dismiss <item> <reason>", "Ask the operator to dismiss one of KARMAX's own faults, which only its check closes otherwise", cobra.MinimumNArgs(2), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		var out workAsked
		on, err := workCall(c.OutOrStdout(), "dismiss", map[string]any{"item": a[0], "reason": strings.Join(a[1:], " "), "by": by}, &out)
		if err != nil || !on {
			return err
		}
		return out.print(c.OutOrStdout(), asJSON)
	})

	sub("join <item> <into>", "Join an item into another of the same company", cobra.ExactArgs(2), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		return post(c, "join", map[string]any{"from": a[0], "into": a[1], "by": by})
	})
	sub("split <item> <event>", "Move an event, and all that came through it, to an item of its own", cobra.ExactArgs(2), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		return post(c, "split", map[string]any{"item": a[0], "event": a[1], "by": by})
	})

	sub("settle <item> <event> <into|new>", "Say where an unsure event belongs: an item (this one or another), or new for one of its own", cobra.ExactArgs(3), func(c *cobra.Command, a []string) error {
		by, err := who()
		if err != nil {
			return err
		}
		into := a[2]
		if into == "new" {
			into = ""
		}
		return post(c, "settle", map[string]any{"item": a[0], "event": a[1], "into": into, "by": by})
	})

	cmd.AddCommand(workMapCmd(who, &asJSON), workHookCmd(), workHooksCmd())
	cmd.AddCommand(workRoutesCmd(&asJSON), workMarkCmd()) // work_routes_cmd.go
	cmd.AddCommand(workInstallCmd(who, &asJSON))
	return cmd
}

func workInstallCmd(who func() (work.Actor, error), asJSON *bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Which KARMAX keeps the record; only one does",
	}
	cmd.AddCommand(&cobra.Command{Use: "take", Short: "Ask the operator to move the record to this machine", Args: cobra.NoArgs,
		Long: "Move the record to this machine, once the operator approves it in their own chat. Stop the other KARMAX first:\nfrom then on it writes nothing.",
		RunE: func(c *cobra.Command, _ []string) error {
			by, err := who()
			if err != nil {
				return err
			}
			var out workAsked
			on, err := workCall(c.OutOrStdout(), "install/take", map[string]any{"by": by}, &out)
			if err != nil || !on {
				return err
			}
			return out.print(c.OutOrStdout(), *asJSON)
		}})
	return cmd
}

// workAsked is the answer to a change that only the operator can approve.
type workAsked struct {
	Asked *api.WorkAsked `json:"asked"`
}

func (a workAsked) print(w io.Writer, asJSON bool) error {
	if a.Asked == nil {
		return errors.New("the daemon did not say whether the operator was asked")
	}
	if asJSON {
		return printJSON(a)
	}
	fmt.Fprintf(w, "The operator was asked, in their own chat. Nothing changes until they approve it there.\n\n%s\n\nproposal %s\n", a.Asked.Change, a.Asked.Proposal)
	return nil
}

func workMapCmd(who func() (work.Actor, error), asJSON *bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "map",
		Short: "Which accounts, repository owners, chats and directories belong to which company",
	}
	show := func(c *cobra.Command, mapped bool) error {
		var out struct {
			Mapped   []work.Mapping `json:"mapped"`
			Unmapped []work.Mapping `json:"unmapped"`
		}
		on, err := workCall(c.OutOrStdout(), "map", nil, &out)
		if err != nil || !on {
			return err
		}
		rows := out.Unmapped
		if mapped {
			rows = out.Mapped
		}
		if *asJSON {
			return printJSON(rows)
		}
		if len(rows) == 0 {
			fmt.Fprintln(c.OutOrStdout(), "nothing")
		}
		for _, m := range rows {
			to := m.Boundary
			if to == "" {
				to = "last seen " + workWhen(m.SeenAt)
			}
			fmt.Fprintf(c.OutOrStdout(), "%s  ->  %s\n", m.Ref, to)
		}
		return nil
	}
	cmd.AddCommand(
		&cobra.Command{Use: "list", Short: "What is mapped", Args: cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error { return show(c, true) }},
		&cobra.Command{Use: "unmapped", Short: "What has sent events and belongs to nobody yet", Args: cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error { return show(c, false) }},
		&cobra.Command{Use: "set <ref> <company>", Short: "Ask the operator to map one, as printed by unmapped, to a company", Args: cobra.ExactArgs(2),
			Long: "Map account:<source>:<account>, owner:<host>:<owner>, chat:<conversation> or dir:<path> to a company.\nIts open items move there, once the operator approves it in their own chat.",
			RunE: func(c *cobra.Command, a []string) error {
				by, err := who()
				if err != nil {
					return err
				}
				var out workAsked
				on, err := workCall(c.OutOrStdout(), "map", map[string]any{"ref": a[0], "boundary": a[1], "by": by}, &out)
				if err != nil || !on {
					return err
				}
				return out.print(c.OutOrStdout(), *asJSON)
			}},
	)
	return cmd
}
