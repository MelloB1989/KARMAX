package main

import (
	"errors"
	"fmt"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/runtime"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

// peopleCmd manages who KARMAX knows, and which handles on which channels are
// theirs. The daemon reads it on every message, so a change needs no restart.
func peopleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "people",
		Short: "Who KARMAX knows on each channel, and which of them is the operator",
		Long: "People and their handles. With KARMAX_PEOPLE=on, whoever sent a message decides whether it\n" +
			"is the operator's; with KARMAX_PEOPLE=shadow KARMAX only logs when that would change the answer.",
		SilenceUsage: true,
	}
	cmd.AddCommand(peopleListCmd(), peopleShowCmd(), peopleSetOperatorCmd(), peopleLinkCmd(),
		peopleUnlinkCmd(), peopleProposalsCmd(), peopleConfirmCmd(), peopleLeftCmd(), peopleAliasesCmd(), peopleForgetAliasCmd(),
		peoplePreviewCmd())
	return cmd
}

// openStoreToRead opens the store so that nothing can be written to it. Only an
// SQLite database can be; another is opened as openStore does.
func openStoreToRead() (*store.Store, error) {
	cfg, err := config.Load(findConfig())
	if err != nil {
		return nil, err
	}
	dsn := cfg.DatabaseDSN()
	if target, err := store.ParseDSN(dsn); err != nil {
		return nil, err
	} else if target.Kind != store.SQLite {
		return openStore()
	}
	return store.OpenReadOnly(dsn, zap.NewNop())
}

// withStoreToRead runs the work of a command that only reads.
func withStoreToRead(fn func(cmd *cobra.Command, s *store.Store, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		s, err := openStoreToRead()
		if err != nil {
			return err
		}
		defer s.Close()
		return fn(cmd, s, args)
	}
}

// withStore runs a command's work with the store open: only to read, for a
// command that has --apply and was not given it.
func withStore(fn func(cmd *cobra.Command, s *store.Store, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if f := cmd.Flags().Lookup("apply"); f != nil && f.Value.String() != "true" {
			return withStoreToRead(fn)(cmd, args)
		}
		s, err := openStore()
		if err != nil {
			return err
		}
		defer s.Close()
		before, berr := operatorIDs(s)
		err = fn(cmd, s, args)
		// Whatever the command was, and also when it failed half-way.
		if after, aerr := operatorIDs(s); berr == nil && aerr == nil {
			reportOperatorChange(s, before, after)
		}
		return err
	}
}

// operatorIDs is every id that counts as the operator's, as the store has it.
func operatorIDs(s *store.Store) ([]string, error) {
	var out []string
	people, err := s.ListPeople()
	if err != nil {
		return nil, err
	}
	for _, p := range people {
		if p.Role != string(identity.RoleOperator) || p.Gone(time.Now()) {
			continue
		}
		hs, err := s.PersonHandles(p.ID)
		if err != nil {
			return nil, err
		}
		for _, h := range hs {
			out = append(out, handleName(h))
		}
	}
	learned, err := runtime.LearnedAliases(s)
	if err != nil {
		return nil, err
	}
	for _, a := range learned {
		out = append(out, "whatsapp "+a.ID+" (learned)")
	}
	return out, nil
}

// reportOperatorChange tells the operator in the app, every time, which ids
// began or stopped counting as theirs: any shell on this account can run these
// commands, so they must at least be seen.
func reportOperatorChange(s *store.Store, before, after []string) {
	var parts []string
	list := func(what string, in, notIn []string) {
		var ids []string
		for _, id := range in {
			if !slices.Contains(notIn, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			parts = append(parts, what+": "+strings.Join(ids, ", "))
		}
	}
	list("now taken as you", after, before)
	list("no longer taken as you", before, after)
	if len(parts) == 0 {
		return
	}
	builtin.PushAppNotificationQuiet(s, "", "setup", "Who counts as you was changed",
		"On KARMAX's command line, "+strings.Join(parts, "; ")+". If that was not you, undo it with `karmax people unlink`, "+
			"and find out who can run commands on that machine.")
}

func peopleListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "List people", Args: cobra.NoArgs,
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, _ []string) error {
			people, err := s.ListPeople()
			if err != nil {
				return err
			}
			if len(people) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "Nobody yet. Start with yourself: karmax people set-operator <channel> <your id there>")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tNAME\tROLE\tCOMPANIES\tHANDLES")
			for _, p := range people {
				hs, err := s.PersonHandles(p.ID)
				if err != nil {
					return err
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\n", p.ID, orDash(p.Name, "-"), p.Role,
					orDash(strings.Join(p.Companies, ", "), "-"), len(hs))
			}
			return w.Flush()
		}),
	}
}

func peopleShowCmd() *cobra.Command {
	return &cobra.Command{
		Use: "show <person>", Short: "Show one person and every handle they have or had", Args: cobra.ExactArgs(1),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			p, ok, err := s.GetPerson(args[0])
			if err != nil {
				return err
			}
			if !ok {
				return store.ErrNoPerson
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "%s  %s, %s\ncompanies: %s\nmember: %s\n", p.ID, orDash(p.Name, "-"), p.Role,
				orDash(strings.Join(p.Companies, ", "), "-"), orDash(p.Member, "-"))
			if p.Left != nil {
				fmt.Fprintf(w, "left: %s\n", p.Left.Local().Format(time.DateOnly))
			}
			hs, err := s.PersonHandleHistory(p.ID)
			if err != nil {
				return err
			}
			for _, h := range hs {
				line := fmt.Sprintf("  %s  (verified by %s, since %s", handleName(h), orDash(h.Verified, "nobody"), h.Since.Format(time.DateOnly))
				if h.Until != nil {
					line += ", until " + h.Until.Format(time.DateOnly)
				}
				fmt.Fprintln(w, line+")")
			}
			return nil
		}),
	}
}

func peopleSetOperatorCmd() *cobra.Command {
	var name, account, person string
	cmd := &cobra.Command{
		Use:   "set-operator <channel> <id>",
		Short: "Say that an id on a channel is you, the operator",
		Example: "  karmax people set-operator whatsapp 15550001111\n" +
			"  karmax people set-operator slack U0123456789 --name 'Ram'",
		Args: cobra.ExactArgs(2),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			h, err := identity.NewHandle(args[0], account, args[1])
			if err != nil {
				return err
			}
			owner, taken, err := s.HandleOwner(h.Channel, h.Account, h.ID)
			if err != nil {
				return err
			}
			if person == "" {
				people, err := s.ListPeople()
				if err != nil {
					return err
				}
				for _, p := range people {
					if p.Role != string(identity.RoleOperator) {
						continue
					}
					if person != "" {
						return errors.New("there is more than one operator: say which with --person")
					}
					person = p.ID
				}
			}
			if taken && owner.PersonID != person {
				return takenBy(owner)
			}
			if person == "" {
				p, err := s.CreatePerson(store.Person{Name: name, Role: string(identity.RoleOperator)})
				if err != nil {
					return err
				}
				person = p.ID
			}
			h.PersonID, h.Verified = person, "operator"
			if err := s.LinkHandle(h); err != nil {
				return err
			}
			if err := s.SetPersonRole(person, string(identity.RoleOperator)); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is the operator (%s).\n", handleName(h), person)
			if h.Channel == "gchat" && h.Account == "" {
				fmt.Fprintln(cmd.OutOrStdout(), "Note: this counts on every channel, so whoever has the token of any webhook channel can write as you. Name yours with --account <channel id>.")
			}
			if h.Channel == "whatsapp" && !strings.HasSuffix(h.ID, "@lid") {
				fmt.Fprintln(cmd.OutOrStdout(), "Note: WhatsApp may send your messages under an internal id instead. KARMAX learns it from a direct message of yours, and KARMAX_PEOPLE=on does not start before it knows how you are addressed. If the id you gave IS an internal one, unlink it and give it with its @lid.")
			}
			if h.Channel == "email" {
				fmt.Fprintln(cmd.OutOrStdout(), "Note: an email's From can be forged and proves nothing, so an email never counts as your command. Add a chat id too.")
			}
			return nil
		}),
	}
	cmd.Flags().StringVar(&name, "name", "", "your name, when you are new here")
	cmd.Flags().StringVar(&account, "account", "", "only on this account of the channel (default: all of them)")
	cmd.Flags().StringVar(&person, "person", "", "the person to make the operator")
	return cmd
}

func peopleLinkCmd() *cobra.Command {
	var name, role, member, account, person string
	var companies []string
	cmd := &cobra.Command{
		Use:   "link <channel> <id>",
		Short: "Give a handle to a person: one KARMAX knows (--person), or a new one (--name)",
		Long: "A handle on the channel 'phone' or 'email' is an address the providers can vouch for: a chat\n" +
			"account they say has it then joins the same person by itself.",
		Example: "  karmax people link slack U0123456789 --name 'Asha' --role colleague --company acme\n" +
			"  karmax people link phone +15550002222 --person p-0123456789ab",
		Args: cobra.ExactArgs(2),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			h, err := identity.NewHandle(args[0], account, args[1])
			if err != nil {
				return err
			}
			r, err := identity.ParseRole(role)
			if err != nil {
				return err
			}
			if (person == "") == (name == "") {
				return errors.New("say whose it is: --person <id> for somebody known, or --name for somebody new")
			}
			if owner, taken, err := s.HandleOwner(h.Channel, h.Account, h.ID); err != nil {
				return err
			} else if taken && owner.PersonID != person {
				return takenBy(owner)
			}
			if person == "" {
				p, err := s.CreatePerson(store.Person{Name: name, Role: string(r), Member: member, Companies: companies})
				if err != nil {
					return err
				}
				person = p.ID
			} else if cmd.Flags().Changed("role") || cmd.Flags().Changed("member") || len(companies) > 0 {
				return errors.New("--role, --member and --company describe somebody new: they go with --name")
			}
			h.PersonID, h.Verified = person, "operator"
			if err := s.LinkHandle(h); err != nil {
				return err
			}
			p, _, err := s.GetPerson(person)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is %s (%s, %s).\n", handleName(h), orDash(p.Name, "-"), p.Role, p.ID)
			return nil
		}),
	}
	cmd.Flags().StringVar(&person, "person", "", "the id of somebody known")
	cmd.Flags().StringVar(&name, "name", "", "the name of somebody new")
	cmd.Flags().StringVar(&role, "role", string(identity.RoleOutsider), "operator, colleague, outsider or bot")
	cmd.Flags().StringArrayVar(&companies, "company", nil, "a company they belong to (repeatable)")
	cmd.Flags().StringVar(&member, "member", "", "their member key in the org")
	cmd.Flags().StringVar(&account, "account", "", "only on this account of the channel (default: all of them)")
	return cmd
}

func peopleUnlinkCmd() *cobra.Command {
	var account string
	cmd := &cobra.Command{
		Use: "unlink <channel> <id>", Short: "Take a handle away from whoever has it; what they said with it stays theirs",
		Args: cobra.ExactArgs(2),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			h, err := identity.NewHandle(args[0], account, args[1])
			if err != nil {
				return err
			}
			had, err := s.UnlinkHandle(h.Channel, h.Account, h.ID, time.Now())
			if err != nil {
				return err
			}
			if !had {
				return fmt.Errorf("nobody has %s", handleName(h))
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s no longer belongs to anyone.\n", handleName(h))
			return nil
		}),
	}
	cmd.Flags().StringVar(&account, "account", "", "the account it was linked on")
	return cmd
}

func peopleProposalsCmd() *cobra.Command {
	return &cobra.Command{
		Use: "proposals", Short: "Handles that may belong to somebody you know", Args: cobra.NoArgs,
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, _ []string) error {
			open, err := s.ListPeopleProposals()
			if err != nil {
				return err
			}
			if len(open) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "Nothing to confirm.")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "KEY\tHANDLE\tSHOWN AS\tMAY BE\tWHY")
			for _, p := range open {
				who, _, err := s.GetPerson(p.PersonID)
				if err != nil {
					return err
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s (%s)\t%s\n", p.Key,
					handleName(store.PersonHandle{Channel: p.Channel, Account: p.Account, ID: p.ID}),
					orDash(p.Name, "-"), orDash(who.Name, "-"), p.PersonID, p.Reason)
			}
			return w.Flush()
		}),
	}
}

func peopleConfirmCmd() *cobra.Command {
	var reject bool
	cmd := &cobra.Command{
		Use: "confirm <key>", Short: "With --reject, say a proposed handle is not theirs", Args: cobra.ExactArgs(1),
		Long: "To say that a proposed handle IS theirs, tell KARMAX in the app or in your own direct chat: \"confirm <key>\".\n" +
			"There it can tell that you said it; anything that can run a command could say it here.",
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			if !reject {
				return fmt.Errorf("a handle is confirmed only by you: tell KARMAX \"confirm %s\" in the app or in your own direct chat (--reject works here)", args[0])
			}
			if err := s.RejectPeopleProposal(args[0]); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "It is not theirs, and you will not be asked again.")
			return nil
		}),
	}
	cmd.Flags().BoolVar(&reject, "reject", false, "it is not theirs")
	return cmd
}

func peopleLeftCmd() *cobra.Command {
	var on string
	var back bool
	cmd := &cobra.Command{
		Use: "left <person>", Short: "Say somebody left: from that day they are an outsider, and no operator", Args: cobra.ExactArgs(1),
		Example: "  karmax people left p-0123456789ab --on 2026-12-01\n  karmax people left p-0123456789ab --back",
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			at := time.Now()
			if on != "" {
				var err error
				if at, err = time.ParseInLocation(time.DateOnly, on, time.Local); err != nil {
					return fmt.Errorf("--on takes a day such as 2026-12-01: %w", err)
				}
			}
			left := &at
			if back {
				left = nil
			}
			if err := s.SetPersonLeft(args[0], left); err != nil {
				return err
			}
			if back {
				fmt.Fprintf(cmd.OutOrStdout(), "%s is here.\n", args[0])
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s left on %s.\n", args[0], at.Format(time.DateOnly))
			return nil
		}),
	}
	cmd.Flags().StringVar(&on, "on", "", "the day they left (default: now)")
	cmd.Flags().BoolVar(&back, "back", false, "they are here after all")
	cmd.MarkFlagsMutuallyExclusive("on", "back")
	return cmd
}

func peopleAliasesCmd() *cobra.Command {
	return &cobra.Command{
		Use: "aliases", Short: "WhatsApp ids KARMAX learned as yours, because they wrote in your own chat", Args: cobra.NoArgs,
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, _ []string) error {
			all, err := runtime.LearnedAliases(s)
			if err != nil {
				return err
			}
			if len(all) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "None learned.")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tWROTE IN YOUR CHAT")
			for _, a := range all {
				fmt.Fprintf(w, "%s\t%s\n", a.ID, a.From)
			}
			return w.Flush()
		}),
	}
}

func peopleForgetAliasCmd() *cobra.Command {
	return &cobra.Command{
		Use: "forget-alias <id>", Short: "Stop taking a learned WhatsApp id as yours", Args: cobra.ExactArgs(1),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			had, err := runtime.ForgetAlias(s, args[0])
			if err != nil {
				return err
			}
			if !had {
				return fmt.Errorf("%s was never learned", args[0])
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is forgotten. Restart KARMAX: until then it still counts as you.\n", args[0])
			return nil
		}),
	}
}

// peoplePreviewCmd opens the database read only, so it can run beside KARMAX.
func peoplePreviewCmd() *cobra.Command {
	return &cobra.Command{
		Use: "preview", Short: "Show what KARMAX_PEOPLE=on would change today; it changes nothing", Args: cobra.NoArgs,
		Long: "Chats and whose they become, and the tasks, reminders, loops and webhooks that would change.\n" +
			"It reads the settings from its own environment: run it with the one KARMAX is started with.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			s, err := store.OpenReadOnly(cfg.DatabaseDSN(), zap.NewNop())
			if err != nil {
				return err
			}
			defer s.Close()
			return runtime.PreviewPeople(cmd.OutOrStdout(), s, cfg, loopkit.Registered(), os.Getenv, time.Now())
		},
	}
}

func handleName(h store.PersonHandle) string {
	if h.Account != "" {
		return h.Channel + "/" + h.Account + " " + h.ID
	}
	return h.Channel + " " + h.ID
}

func takenBy(h store.PersonHandle) error {
	return fmt.Errorf("%w (%s): run `karmax people unlink` first", store.ErrHandleTaken, h.PersonID)
}
