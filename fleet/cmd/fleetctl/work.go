package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const workUse = `work note "<progress, a blocker or a decision>" [--task ID]`

// workCmd is `work note`: progress on the work item the caller's task is on.
func workCmd(args []string) error {
	if len(args) == 0 || args[0] != "note" {
		return errors.New("usage: fleetctl " + workUse)
	}
	var task string
	_, pos, err := flags("work note", args[1:], func(fs *flag.FlagSet) { fs.StringVar(&task, "task", "", "") })
	if err != nil {
		return err
	}
	text := strings.Join(pos, " ")
	if strings.TrimSpace(text) == "" {
		return errors.New("usage: fleetctl " + workUse)
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	// Its own id, so that one sent again after a lost answer is not two.
	if err := doAgain(c, "POST", "/v1/work/note", map[string]string{"task": task, "text": text, "id": rand.Text()}, nil); err != nil {
		return err
	}
	fmt.Println("noted: fleetd puts it on the work item, later if KARMAX is away")
	return nil
}

// packsCmd is `memory packs`: how many tasks started with a memory pack.
func packsCmd(args []string) error {
	since, asJSON := "14d", false
	_, pos, err := flags("memory packs", args, func(fs *flag.FlagSet) {
		fs.StringVar(&since, "since", since, "")
		fs.BoolVar(&asJSON, "json", false, "")
	})
	if err != nil {
		return err
	}
	ago, err := days(since)
	if err != nil || len(pos) > 0 {
		return errors.New("usage: fleetctl memory packs [--since 14d] [--json]")
	}
	q := url.Values{"since": {time.Now().Add(-ago).UTC().Format(time.RFC3339)}}
	return getAndPrint(jsonFlag(asJSON), "/v1/memory/packs?"+q.Encode(), func(raw json.RawMessage) error {
		var c ledger.PackCount
		if err := json.Unmarshal(raw, &c); err != nil {
			return err
		}
		printPacks(os.Stdout, c)
		return nil
	})
}

// days reads "14d" as well as Go's durations.
func days(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		d, err := strconv.Atoi(n)
		if err != nil || d < 1 || d > 3650 {
			return 0, fmt.Errorf("%q is not a number of days", s)
		}
		return time.Duration(d) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err == nil && d <= 0 {
		err = fmt.Errorf("%q is not in the past", s)
	}
	return d, err
}

func printPacks(w io.Writer, c ledger.PackCount) {
	fmt.Fprintf(w, "%d of %d of the operator's tasks since %s started with a memory pack; %d were on a work item\n",
		c.Packs, c.Tasks, c.Since.Local().Format("2006-01-02 15:04"), c.Items)
	for _, r := range c.Why {
		fmt.Fprintf(w, "  %4d without: %s\n", r.Tasks, r.Why)
	}
	if c.Others > 0 {
		fmt.Fprintf(w, "%d more tasks may never have one: they were not the operator's own\n", c.Others)
	}
}

func packShown(w *ledger.TaskWork) string {
	switch {
	case w == nil || w.Pack == "":
		return "-"
	case w.PackWhy != "":
		return w.Pack + ": " + w.PackWhy
	}
	return w.Pack
}

func itemShown(w *ledger.TaskWork) string {
	switch {
	case w == nil || w.Item == "":
		return "-"
	case w.Link == ledger.LinkRefused:
		return w.Item + " (not linked)"
	case w.Own == ledger.OwnOther:
		return w.Item + " (another's)"
	}
	return w.Item
}
