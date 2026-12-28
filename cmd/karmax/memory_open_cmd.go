package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/MelloB1989/karmax/internal/memory"
)

// openCall asks the daemon, and gives back its result.
func openCall(body map[string]any, out any) error {
	res, err := apiPOSTJSON("/api/memory/open", body, time.Hour)
	if err != nil {
		return err
	}
	b, err := json.Marshal(res["result"])
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func openBy() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

// readList reads a file that 'open propose' made.
func readList(file string) (p memory.Proposal, err error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("%s: %w", file, err)
	}
	return p, nil
}

// readGroups reads the conversations of a --groups file, one on a line. The
// daemon says of one that is none.
func readGroups(file string) (out []string, err error) {
	if file == "" {
		return nil, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s names no conversation", file)
	}
	return out, nil
}

const groupsUsage = "a file with the conversations that you know to be groups, one on a line, as a note's source has them (conv:gchat:<account>/spaces/<id>): an older note does not say it"

// leftOut says how many notes no list can hold, and why.
func leftOut(p memory.Proposal) (out string) {
	if p.OnlyUnknown {
		return fmt.Sprintf("This list is only of notes of which it is not known where they are from: %d were looked at whose source was never recorded, and %d that a scheduled run wrote down. ANY OF THEM MAY COME FROM A DIRECT CHAT. That the model takes one for the organisation's is no reason to open it: keep only what you know to be for all. Only 'open --unknown-read' opens them. %d notes with a recorded source are not in it\n", p.Unknown, p.Scheduled, p.Recorded) + outdated(p)
	}
	if p.Unknown > 0 {
		out += fmt.Sprintf("%d notes were left out: where they are from, or some of what is in them, was never recorded, so they may be from a direct chat\n", p.Unknown)
	}
	if p.Scheduled > 0 {
		out += fmt.Sprintf("%d notes were left out: a scheduled run wrote them down, and may have read it in a direct chat\n", p.Scheduled)
	}
	if p.Parted > 0 {
		out += fmt.Sprintf("%d of the notes that were left out have facts that are in the list, each on a line of its own: only the rest of the note may be from a direct chat, or is left out for another reason\n", p.Parted)
	}
	return out + outdated(p)
}

func outdated(p memory.Proposal) (out string) {
	if p.Outdated > 0 {
		out += fmt.Sprintf("%d notes were left out: another note says that some of what is in them is so no more\n", p.Outdated)
	}
	return out
}

// readByPerson asks who is at the terminal to say that they have read the notes
// of which it is not known where they are from. An agent, a loop or a script has
// no terminal, and may not open these.
func readByPerson(c *cobra.Command, terminal bool, notes int, boundary string) error {
	if !terminal {
		return errors.New("--unknown-read is for a person at a terminal, who has read the list. No agent, loop or script may use it")
	}
	fmt.Fprintf(c.OutOrStdout(), "Each of these %d notes may come from a direct chat, and all of %s will be told them. %s If you have read every one and know that it is for all, type the name of the boundary: ", notes, boundary, memory.JudgeByWords)
	var said string
	if _, err := fmt.Fscanln(c.InOrStdin(), &said); err != nil || said != boundary {
		return errors.New("nothing was opened")
	}
	return nil
}

// countedByPerson has whoever opens the usual list say how many notes they have
// read: with --read (given), or typed at a terminal. A list that was not looked
// at, or was cut since, has another number.
func countedByPerson(c *cobra.Command, terminal bool, given *int, notes int, boundary string) error {
	if given == nil {
		if !terminal {
			return fmt.Errorf("say with --read how many notes of the list you have read. %s", memory.JudgeByWords)
		}
		fmt.Fprintf(c.OutOrStdout(), "All of %s will be told each note of this list. %s If you have read every one and know that it is for all, type how many notes the list has: ", boundary, memory.JudgeByWords)
		var said int
		if _, err := fmt.Fscanln(c.InOrStdin(), &said); err != nil {
			return errors.New("nothing was opened: that is no number")
		}
		given = &said
	}
	if *given != notes {
		return fmt.Errorf("nothing was opened: the list does not have %d notes. Read it again, and count them", *given)
	}
	return nil
}

func memoryOpenCmd() *cobra.Command {
	var boundary, list, groups string
	var unknown bool
	var read int
	cmd := &cobra.Command{
		Use:   "open --list <file> --boundary <name>",
		Short: "Copy the notes of a list that you have read into what a boundary shares",
		Long:  "Copy notes into the shared section of a boundary (memory.shared in karmax.yaml). The list is a file made by 'open propose', which you have read and cut. Take out whole notes only: one whose words were changed in the list is not opened. Neither is a note that changed since, a person's page, what was said in a direct chat, or a note of which it was never recorded where it is from, or that a scheduled run wrote down. Those have a list of their own (open propose --with-unknown), which only a person who has read it opens, with --unknown-read. The notes themselves stay as they are. When one is corrected, forgotten or outdated later, its copy is taken back by itself.",
		Args:  cobra.NoArgs, SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			p, err := readList(list)
			if err != nil {
				return err
			}
			if len(p.Lines) == 0 {
				return errors.New("the list has no notes")
			}
			terminal := term.IsTerminal(int(os.Stdin.Fd()))
			var given *int
			if c.Flags().Changed("read") {
				given = &read
			}
			if !unknown || given != nil {
				if err := countedByPerson(c, terminal, given, len(p.Lines), boundary); err != nil {
					return err
				}
			}
			if unknown {
				if err := readByPerson(c, terminal, len(p.Lines), boundary); err != nil {
					return err
				}
			}
			said, err := readGroups(groups)
			if err != nil {
				return err
			}
			var o memory.Opened
			if err := openCall(map[string]any{"do": "open", "boundary": boundary, "list": filepath.Base(list), "by": openBy(), "lines": p.Lines, "read": len(p.Lines), "unknown_read": unknown, "groups": said}, &o); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "%d opened. Take the list back with: karmax memory close --boundary %s --list %s\n", o.Opened, boundary, o.List)
			for _, n := range o.Not {
				fmt.Fprintln(c.OutOrStdout(), "not opened:", n)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&boundary, "boundary", "", "whose shared section")
	cmd.Flags().StringVar(&list, "list", "", "the file with the notes")
	cmd.Flags().BoolVar(&unknown, "unknown-read", false, "open a list made with --with-unknown: you have read each note, and it is for all")
	cmd.Flags().IntVar(&read, "read", 0, "how many notes the list has: you have read each, and it is for all. Without it you are asked at the terminal")
	cmd.Flags().StringVar(&groups, "groups", "", groupsUsage+". Give the file that the list was made with")
	_, _ = cmd.MarkFlagRequired("boundary"), cmd.MarkFlagRequired("list")
	cmd.AddCommand(memoryProposeCmd())
	return cmd
}

func memoryProposeCmd() *cobra.Command {
	var boundary, out, from, groups string
	var most int
	var dry, unknown bool
	cmd := &cobra.Command{
		Use: "propose", Short: "Have the model sort the notes, and write those of the organisation to a file to read; opens nothing", Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			if out == "" && !dry {
				return errors.New("--out is needed, but for --dry-run")
			}
			var ids []string
			if from != "" {
				old, err := readList(from)
				if err != nil {
					return err
				}
				for _, l := range old.Lines {
					ids = append(ids, l.ID)
				}
				if len(ids) == 0 {
					return fmt.Errorf("%s has no notes", from)
				}
			}
			said, err := readGroups(groups)
			if err != nil {
				return err
			}
			var p memory.Proposal
			if err := openCall(map[string]any{"do": "propose", "boundary": boundary, "max_calls": most, "dry": dry, "with_unknown": unknown, "ids": ids, "groups": said}, &p); err != nil {
				return err
			}
			if dry {
				fmt.Fprintf(c.OutOrStdout(), "it would take %d calls of the model; %d notes would be left out by --max-calls, %d were judged by an earlier run\n%s", p.Calls, p.Left, p.Known, leftOut(p))
				return nil
			}
			b, err := json.MarshalIndent(p, "", "  ")
			if err != nil {
				return err
			}
			f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			if _, err = f.Write(append(b, '\n')); err != nil {
				f.Close()
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "%d for the organisation are in %s; %d private, %d unsure, %d open already, %d not judged; %d calls. Read the file and take out what is not for all, whole notes only.\n%s",
				len(p.Lines), out, p.Private, p.Unsure, p.Open, p.Left, p.Calls, leftOut(p))
			return f.Close()
		},
	}
	cmd.Flags().StringVar(&boundary, "boundary", "", "whose shared section")
	cmd.Flags().StringVar(&out, "out", "", "the new file")
	cmd.Flags().IntVar(&most, "max-calls", 50, "at most so many calls of the model, of 20 notes each")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "only say how many calls it would take")
	cmd.Flags().BoolVar(&unknown, "with-unknown", false, "list the notes of which it is not known where they are from, and no others, each with a warning")
	cmd.Flags().StringVar(&from, "from-list", "", "look only at the notes of this older list, and make it anew")
	cmd.Flags().StringVar(&groups, "groups", "", groupsUsage)
	_ = cmd.MarkFlagRequired("boundary")
	return cmd
}

func memoryCloseCmd() *cobra.Command {
	var boundary, list string
	var unknown, all bool
	cmd := &cobra.Command{
		Use: "close [id...]", Short: "Take notes, or a whole list, out of what a boundary shares", SilenceUsage: true,
		RunE: func(c *cobra.Command, ids []string) error {
			if _, err := os.Stat(list); list != "" && err == nil {
				p, err := readList(list)
				if err != nil {
					return err
				}
				list = memory.ListID(filepath.Base(list), p.Lines)
			}
			var o struct {
				Closed int      `json:"closed"`
				Still  []string `json:"still"`
			}
			if err := openCall(map[string]any{"do": "close", "boundary": boundary, "list": list, "ids": ids, "unknown": unknown, "all": all}, &o); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "%d taken out\n", o.Closed)
			if len(o.Still) > 0 {
				fmt.Fprintf(c.OutOrStdout(), "shared with %s still, by list: %s\n", boundary, strings.Join(o.Still, ", "))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&boundary, "boundary", "", "whose shared section")
	cmd.Flags().StringVar(&list, "list", "", "the list's file, as it was opened, or the name that 'open' printed")
	cmd.Flags().BoolVar(&unknown, "unknown", false, "all that was opened with --unknown-read, by any list")
	cmd.Flags().BoolVar(&all, "all", false, "all that was opened for this boundary")
	_ = cmd.MarkFlagRequired("boundary")
	return cmd
}
