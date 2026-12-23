package workroute

import (
	"context"
	"encoding/json"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// Reviewed is one line of the route log with what a person needs to say
// whether it was right.
type Reviewed struct {
	work.Route
	EventTitle string `json:"event_title"`
	EventAt    int64  `json:"event_at"`
	// Item is where the event is now; ItemTitle is of the item it was put on.
	Item      string   `json:"item"`
	ItemTitle string   `json:"item_title"`
	Links     []Linked `json:"links,omitempty"`
	Asked     int      `json:"asked,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	// Waiting: the model still has to be asked about it.
	Waiting bool `json:"waiting,omitempty"`
}

// reviewScan bounds how far back one review looks for enough lines.
const reviewScan = 5000

type Linked struct {
	Item  string  `json:"item"`
	P     float64 `json:"p"`
	Title string  `json:"title"`
}

// Review is the newest decisions, all or only those nobody has marked. With
// joins, only the ones where the model put an event on an item that existed,
// which are the ones worth checking.
func Review(ctx context.Context, svc work.Service, st *store.Store, unmarked, joins bool, limit int) ([]Reviewed, error) {
	routes, err := svc.Routes(ctx, unmarked, reviewScan)
	if err != nil {
		return nil, err
	}
	out := []Reviewed{}
	for _, rt := range routes {
		if len(out) == limit {
			break
		}
		if joins && rt.How != work.Judged {
			continue
		}
		v := Reviewed{Route: rt}
		var d Decision
		err := st.WorkRead(func(t *store.WorkTx) error {
			row, ok, err := t.Decision(rt.EventID)
			if err != nil {
				return err
			}
			if ok {
				v.EventAt, v.Waiting = row.At, row.Waiting == 1
				_ = json.Unmarshal([]byte(row.Doc), &d)
			}
			ev, ok, err := t.Event(rt.EventID)
			if ok {
				v.EventTitle, v.Item = ev.Title, ev.ItemID
			}
			return err
		})
		if err != nil {
			return nil, err
		}
		title := func(id string) string {
			it, err := svc.Get(ctx, id)
			if err != nil {
				return ""
			}
			return it.Title
		}
		// The item as it was chosen, so that a later join or split does not
		// change what is being judged.
		if v.ItemTitle = title(first(rt.Chosen, v.Item)); v.Item == "" {
			v.Item = rt.Chosen
		}
		for _, l := range d.Links {
			v.Links = append(v.Links, Linked{Item: l.Item, P: l.P, Title: title(l.Item)})
		}
		v.Asked, v.Reason = d.Asked, d.Reason
		out = append(out, v)
	}
	return out, nil
}
