package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/spf13/cobra"
)

// selfcareCmd is what packaging/ship/karmax-ship asks of the binary that runs.
func selfcareCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "selfcare", Short: "What karmax-ship asks before it replaces this binary"}
	cmd.AddCommand(&cobra.Command{
		Use:   "approved <revision>",
		Short: "Print when the operator approved shipping a revision, in Unix milliseconds",
		Long: "Looks in KARMAX's own record of approvals for a proposal of kind " + selfcare.ShipApproval + " whose action names the\n" +
			"whole revision, approved by the operator in the last week. What the operating policy cleared does not count.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if apiToken() == "" {
				return errors.New("the API asks for no token here, so anybody could have approved it")
			}
			st, err := openStore()
			if err != nil {
				return err
			}
			defer st.Close()
			at, ok, err := selfcare.ShipApproved(st, args[0], time.Now())
			if err != nil {
				return err
			}
			if !ok {
				return errors.New("the operator has not approved it")
			}
			fmt.Fprintln(cmd.OutOrStdout(), at.UnixMilli())
			return nil
		},
	}, &cobra.Command{
		Use:   "backup <file>",
		Short: "Copy the database in use to a new file, if there is room",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			return backupDatabase(cfg.DatabaseDSN(), args[0])
		},
	}, &cobra.Command{
		Use:   "running",
		Short: "Print how many turns, loop runs and sub-agents run now",
		Args:  cobra.NoArgs,
		RunE: withStoreOut(func(st *store.Store, out io.Writer, _ []string) error {
			n, err := st.RunningNow()
			if err == nil {
				fmt.Fprintln(out, n)
			}
			return err
		}),
	}, &cobra.Command{
		Use:   "outbox",
		Short: "Print how many writes of the work record wait to be sent",
		Args:  cobra.NoArgs,
		RunE: withStoreOut(func(st *store.Store, out io.Writer, _ []string) error {
			var n int
			err := st.WorkRead(func(t *store.WorkTx) (err error) {
				n, _, _, err = t.StateCounts()
				return err
			})
			if err == nil {
				fmt.Fprintln(out, n)
			}
			return err
		}),
	}, &cobra.Command{
		Use:   "export <directory>",
		Short: "Save the writes that wait to be sent, one JSON object a line",
		Args:  cobra.ExactArgs(1),
		RunE: withStoreOut(func(st *store.Store, _ io.Writer, args []string) error {
			return exportOutbox(st, filepath.Join(args[0], "state-outbox.jsonl"))
		}),
	})
	return cmd
}

func withStoreOut(do func(*store.Store, io.Writer, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		st, err := openStore()
		if err != nil {
			return err
		}
		defer st.Close()
		return do(st, cmd.OutOrStdout(), args)
	}
}

func exportOutbox(st *store.Store, file string) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	const page = 500
	enc := json.NewEncoder(f)
	err = st.WorkRead(func(t *store.WorkTx) error {
		for after := ""; ; {
			rows, err := t.StateRows(after, page)
			if err != nil {
				return err
			}
			for _, r := range rows {
				after = r.Key
				if r.Status == store.StatePending {
					if err := enc.Encode(r); err != nil {
						return err
					}
				}
			}
			if len(rows) < page {
				return nil
			}
		}
	})
	return errors.Join(err, f.Sync(), f.Close())
}

func backupDatabase(db, file string) error {
	if _, err := os.Lstat(file); err == nil {
		return fmt.Errorf("%s exists", file)
	}
	if err := roomFor(db, filepath.Dir(file)); err != nil {
		return err
	}
	if err := store.CopySQLite(db, file); err != nil {
		return errors.Join(err, os.Remove(file))
	}
	return os.Chmod(file, 0o600)
}
