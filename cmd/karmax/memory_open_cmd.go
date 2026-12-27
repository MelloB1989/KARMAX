package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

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

func memoryOpenCmd() *cobra.Command {
	var boundary, list string
	cmd := &cobra.Command{
		Use:   "open --list <file> --boundary <name>",
		Short: "Copy the notes of a list that you have read into what a boundary shares",
		Long:  "Copy notes into the shared section of a boundary (memory.shared in karmax.yaml). The list is a file made by 'open propose', which you have read and cut. A note that changed since, a person's page, and what was said in a direct chat are not opened. The notes themselves stay as they are.",
		Args:  cobra.NoArgs, SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			b, err := os.ReadFile(list)
			if err != nil {
				return err
			}
			var p memory.Proposal
			if err := json.Unmarshal(b, &p); err != nil {
				return fmt.Errorf("%s: %w", list, err)
			}
			if len(p.Lines) == 0 {
				return errors.New("the list has no notes")
			}
			var o memory.Opened
			if err := openCall(map[string]any{"do": "open", "boundary": boundary, "list": filepath.Base(list), "by": openBy(), "lines": p.Lines}, &o); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "%d opened. Take the list back with: karmax memory close --boundary %s --list %s\n", o.Opened, boundary, filepath.Base(list))
			for _, n := range o.Not {
				fmt.Fprintln(c.OutOrStdout(), "not opened:", n)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&boundary, "boundary", "", "whose shared section")
	cmd.Flags().StringVar(&list, "list", "", "the file with the notes")
	_, _ = cmd.MarkFlagRequired("boundary"), cmd.MarkFlagRequired("list")
	cmd.AddCommand(memoryProposeCmd())
	return cmd
}

func memoryProposeCmd() *cobra.Command {
	var boundary, out string
	var most int
	var dry bool
	cmd := &cobra.Command{
		Use: "propose", Short: "Have the model sort the notes, and write those of the organisation to a file to read; opens nothing", Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			if out == "" && !dry {
				return errors.New("--out is needed, but for --dry-run")
			}
			var p memory.Proposal
			if err := openCall(map[string]any{"do": "propose", "boundary": boundary, "max_calls": most, "dry": dry}, &p); err != nil {
				return err
			}
			if dry {
				fmt.Fprintf(c.OutOrStdout(), "it would take %d calls of the model; %d notes would be left out by --max-calls\n", p.Calls, p.Left)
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
			fmt.Fprintf(c.OutOrStdout(), "%d for the organisation are in %s; %d private, %d unsure, %d open already, %d not judged; %d calls. Read the file and take out what is not for all.\n",
				len(p.Lines), out, p.Private, p.Unsure, p.Open, p.Left, p.Calls)
			return f.Close()
		},
	}
	cmd.Flags().StringVar(&boundary, "boundary", "", "whose shared section")
	cmd.Flags().StringVar(&out, "out", "", "the new file")
	cmd.Flags().IntVar(&most, "max-calls", 50, "at most so many calls of the model, of 20 notes each")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "only say how many calls it would take")
	_ = cmd.MarkFlagRequired("boundary")
	return cmd
}

func memoryCloseCmd() *cobra.Command {
	var boundary, list string
	cmd := &cobra.Command{
		Use: "close [id...]", Short: "Take notes, or a whole list, out of what a boundary shares", SilenceUsage: true,
		RunE: func(c *cobra.Command, ids []string) error {
			var o struct {
				Closed int `json:"closed"`
			}
			if err := openCall(map[string]any{"do": "close", "boundary": boundary, "list": list, "ids": ids}, &o); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "%d taken out\n", o.Closed)
			return nil
		},
	}
	cmd.Flags().StringVar(&boundary, "boundary", "", "whose shared section")
	cmd.Flags().StringVar(&list, "list", "", "the list's file name")
	_ = cmd.MarkFlagRequired("boundary")
	return cmd
}
