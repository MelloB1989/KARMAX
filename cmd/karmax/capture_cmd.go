package main

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/MelloB1989/karmax/internal/chatmemory"
)

// newCaptureCmd is `karmax capture --dry-run DIR`: what capture would keep
// from a directory of Claude Code transcripts, writing nothing.
func newCaptureCmd() *cobra.Command {
	var dir, recorded string
	cmd := &cobra.Command{
		Use:   "capture",
		Short: "Show what memory capture would keep from a directory of session transcripts",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dir == "" {
				return errors.New("capture runs only as --dry-run DIR")
			}
			if recorded == "" {
				return errors.New("--recorded FILE is needed: the dry run replays recorded decisions and calls no model")
			}
			model, err := chatmemory.LoadRecorded(recorded)
			if err != nil {
				return err
			}
			_, err = chatmemory.DryRun(cmd.Context(), dir, model, nil, cmd.OutOrStdout())
			return err
		},
	}
	cmd.Flags().StringVar(&dir, "dry-run", "", "directory of transcripts (*.jsonl) to read; nothing is written")
	cmd.Flags().StringVar(&recorded, "recorded", "", "JSON file of recorded proposals and verdicts")
	return cmd
}
