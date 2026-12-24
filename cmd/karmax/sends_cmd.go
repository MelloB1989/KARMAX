package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/spf13/cobra"
)

// sendsCmd lists the sends that may not have arrived. It only reads.
func sendsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "sends",
		Short: "List messages that may or may not have been sent",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			s, err := openStore()
			if err != nil {
				return err
			}
			defer s.Close()
			sends, err := comms.UnsettledSends(s)
			if err != nil {
				return err
			}
			if len(sends) == 0 {
				fmt.Println("no messages of unknown outcome")
				return nil
			}
			for _, r := range sends {
				state := "may or may not have been sent"
				if r.State == comms.SendPending && !r.Wire {
					state = "not sent"
				}
				if r.No != 0 {
					state = fmt.Sprintf("%d: %s", r.No, state)
				}
				to := r.Target
				if r.Hidden != "" {
					to += " (hidden copy to " + r.Hidden + ")"
				}
				fmt.Printf("%s  %s  to %s on %s  %s\n", r.At.Local().Format(time.RFC3339), state, to, r.Service, strconv.Quote(r.Text))
			}
			return nil
		},
	}
}
