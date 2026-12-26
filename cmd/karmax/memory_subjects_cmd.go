package main

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// subjectTypes are the types this command writes; people are written with
// `karmax people` and `karmax memory people`.
var subjectTypes = []string{store.SubjectCompany, store.SubjectProject, store.SubjectGroup, store.SubjectTopic}

// memorySubjectsCmd is `karmax memory subjects`: what a fact can be about
// (docs/STRUCTURED-FACTS.md), and the names that are no subject yet.
func memorySubjectsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "subjects",
		Short: "Companies, projects, groups and topics facts are about, and their names",
		Long: "The fact check (KARMAX_MEMORY_FACTCHECK) files every fact under one subject. This lists the subjects it knows and the names it does not.\n" +
			"People are kept with `karmax people` and `karmax memory people`. Without --apply nothing is written. A running daemon sees a change within a minute.",
	}
	alias := &cobra.Command{Use: "alias", Short: "Other names a subject goes by"}
	alias.AddCommand(memorySubjectsAliasCmd(true), memorySubjectsAliasCmd(false))
	cmd.AddCommand(memorySubjectsListCmd(), memorySubjectsUnresolvedCmd(), memorySubjectsAddCmd(), alias)
	return cmd
}

func checkSubjectType(typ string) error {
	if typ == store.SubjectPerson {
		return fmt.Errorf("people are added with `karmax people add` and named with `karmax memory people alias add`")
	}
	if !slices.Contains(subjectTypes, typ) {
		return fmt.Errorf("%q is no type of subject: %s", typ, strings.Join(subjectTypes, ", "))
	}
	return nil
}

func memorySubjectsListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list [type]", Short: "Every subject, with its id and names", Args: cobra.MaximumNArgs(1),
		RunE: withStoreToRead(func(cmd *cobra.Command, s *store.Store, args []string) error {
			all, err := s.Subjects()
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "SUBJECT\tID\tNAMES")
			if len(args) == 0 || args[0] == store.SubjectPerson {
				fmt.Fprintf(w, "person:%s\t-\t(the operator, by the names and logins in the configuration)\n", store.OperatorSlug)
			}
			for _, x := range all {
				if len(args) == 0 || args[0] == x.Type {
					fmt.Fprintf(w, "%s:%s\t%s\t%s\n", x.Type, x.Slug, x.ID, orDash(strings.Join(x.Names, ", "), "-"))
				}
			}
			return w.Flush()
		}),
	}
}

func memorySubjectsUnresolvedCmd() *cobra.Command {
	return &cobra.Command{
		Use: "unresolved", Short: "Names facts were about that are no known subject, most seen first", Args: cobra.NoArgs,
		RunE: withStoreToRead(func(cmd *cobra.Command, s *store.Store, _ []string) error {
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "TYPE\tNAME\tSEEN\tLAST\tFILED AT")
			for _, typ := range append([]string{store.SubjectPerson}, subjectTypes...) {
				names, err := s.UnresolvedSubjects(typ)
				if err != nil {
					return err
				}
				for _, n := range names {
					fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n", typ, n.Name, n.Seen, n.LastAt.Local().Format(time.DateOnly), n.LastPath)
				}
			}
			return w.Flush()
		}),
	}
}

func memorySubjectsAddCmd() *cobra.Command {
	var apply bool
	cmd := &cobra.Command{
		Use: "add <type> <name>", Short: "Make a name a subject: " + strings.Join(subjectTypes, ", "), Args: cobra.ExactArgs(2),
		Example: "  karmax memory subjects add project contoso/kite --apply",
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			typ, name := args[0], args[1]
			if err := checkSubjectType(typ); err != nil {
				return err
			}
			id, names := memory.SubjectID(typ, name)
			if id == "" {
				return fmt.Errorf("no name in %q", name)
			}
			if slug, has, err := s.SubjectSlug(typ, id); err != nil {
				return err
			} else if has {
				return fmt.Errorf("%s:%s is there already", typ, slug)
			}
			w := cmd.OutOrStdout()
			for _, n := range names {
				if others, err := s.SubjectsByAlias(typ, n); err != nil {
					return err
				} else if len(others) > 0 {
					fmt.Fprintf(w, "%q is already a name of %s %s: it will name neither\n", n, typ, strings.Join(others, ", "))
				}
			}
			if !apply {
				fmt.Fprintf(w, "would add %s %s, named %s\nnothing was written: --apply does it\n", typ, id, strings.Join(names, ", "))
				return nil
			}
			slug, err := s.GiveSubjectSlug(typ, id, names[0])
			if err != nil {
				return err
			}
			for _, n := range names {
				if err := nameSubject(s, typ, id, n); err != nil {
					return err
				}
			}
			fmt.Fprintf(w, "added %s:%s\n", typ, slug)
			return nil
		}),
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "write it; without it, only say what would be written")
	return cmd
}

// nameSubject gives a subject a name, which is then no longer an unresolved one.
func nameSubject(s *store.Store, typ, id, name string) error {
	if err := s.AddSubjectAlias(typ, id, name); err != nil {
		return err
	}
	for _, t := range []string{typ, store.SubjectTopic} { // counted as a topic when nothing said its type
		if err := s.ForgetUnresolvedSubject(t, name); err != nil {
			return err
		}
	}
	return nil
}

// subjectNamed is a subject by id, slug or a name only it has.
func subjectNamed(s *store.Store, typ, name string) (store.Subject, error) {
	all, err := s.Subjects()
	if err != nil {
		return store.Subject{}, err
	}
	var hits []store.Subject
	for _, x := range all {
		if x.Type != typ {
			continue
		}
		if x.ID == name || x.Slug == name {
			return x, nil
		}
		if slices.ContainsFunc(x.Names, func(n string) bool { return store.AliasKey(n) == store.AliasKey(name) }) {
			hits = append(hits, x)
		}
	}
	switch len(hits) {
	case 0:
		return store.Subject{}, fmt.Errorf("%w: no %s is called %q", store.ErrNoSubject, typ, name)
	case 1:
		return hits[0], nil
	}
	return store.Subject{}, fmt.Errorf("%q is %d of type %s: give an id", name, len(hits), typ)
}

func memorySubjectsAliasCmd(add bool) *cobra.Command {
	use, short := "add <type> <subject> <name>", "Say that a subject goes by another name"
	if !add {
		use, short = "remove <type> <subject> <name>", "Take a name away from a subject"
	}
	var apply bool
	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(3),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			typ, name := args[0], args[2]
			if err := checkSubjectType(typ); err != nil {
				return err
			}
			x, err := subjectNamed(s, typ, args[1])
			if err != nil {
				return err
			}
			if store.AliasKey(name) == "" {
				return fmt.Errorf("no name in %q", name)
			}
			w := cmd.OutOrStdout()
			has := slices.ContainsFunc(x.Names, func(n string) bool { return store.AliasKey(n) == store.AliasKey(name) })
			if !add && !has {
				return fmt.Errorf("%s:%s does not go by %q", typ, x.Slug, name)
			}
			if others, err := s.SubjectsByAlias(typ, name); err != nil {
				return err
			} else if add && !has && len(others) > 0 {
				fmt.Fprintf(w, "%q is also a name of %s %s: it names neither, until one of them loses it\n", name, typ, strings.Join(others, ", "))
			}
			does := "goes by"
			if !add {
				does = "no longer goes by"
			}
			if !apply {
				fmt.Fprintf(w, "would write: %s:%s %s %q\nnothing was written: --apply does it\n", typ, x.Slug, does, name)
				return nil
			}
			if add {
				err = nameSubject(s, typ, x.ID, name)
			} else {
				_, err = s.RemoveSubjectAlias(typ, x.ID, name)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "%s:%s %s %q\n", typ, x.Slug, does, name)
			return nil
		}),
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "write it; without it, only say what would be written")
	return cmd
}
