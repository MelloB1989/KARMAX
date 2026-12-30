package fleetctl

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// peopleCmd is `fleetctl people`: who may chat, and who of them is not set up (docs/FLEET-ACCESS.md).
func peopleCmd(args []string) error {
	return getAndPrint(args, fleetapi.PathPeopleSetup, func(raw json.RawMessage) error {
		var p fleetapi.PeopleSetup
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		return printPeople(os.Stdout, p, time.Local)
	})
}

func printPeople(out io.Writer, p fleetapi.PeopleSetup, zone *time.Location) error {
	if p.Warning != "" {
		fmt.Fprintln(out, "warning:", p.Warning)
	}
	if len(p.People) == 0 {
		fmt.Fprintln(out, "Nobody is in a group that may chat.")
		return nil
	}
	at := func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return t.In(zone).Format("2006-01-02 15:04")
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "WHO\tMISSING\tCLIENT\tTOKEN\tSETUP\tLAST FETCH\tLAST SEEN\tCHATS\tGROUPS")
	for _, x := range p.People {
		fetch := at(x.LastFetch)
		if x.LastFile != "" {
			fetch += " " + x.LastFile
		}
		card := "-"
		if c := x.Card; c != nil {
			card = c.Card
			if c.Reason != "" {
				card += ": " + c.Reason
			}
			card += " " + at(c.At)
		}
		fmt.Fprintln(w, strings.Join([]string{x.Login, dash(strings.Join(x.Missing, ", ")), dash(x.Client), dash(x.Token), card,
			fetch, at(x.LastSeen), strconv.Itoa(x.ChatsOpen), strings.Join(x.Groups, ", ")}, "\t"))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	t := p.Totals
	_, err := fmt.Fprintf(out, "%d people: %d set up, %d with something missing (%d never came, %d without a client version, %d without a good token)\n",
		t.People, t.SetUp, t.People-t.SetUp, t.NoVisit, t.NoClient, t.NoToken)
	return err
}
