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
	// Words are only there when asked for, and while the event log has them.
	Words *Words `json:"words,omitempty"`
}

// Words are what was said: by the event, and on its item before it, oldest
// first. They are masked, and never stored a second time.
type Words struct {
	Event Said   `json:"event"`
	Item  []Said `json:"item,omitempty"`
}

type Said struct {
	At    int64  `json:"at"`
	From  string `json:"from,omitempty"`
	Where string `json:"where,omitempty"`
	Text  string `json:"text"`
}

// ReviewQuery picks what to review.
type ReviewQuery struct {
	Unmarked bool // only those nobody has marked
	// Joins: only the events put on an item that existed, by a fact or by the
	// model, which are the ones that can be wrong.
	Joins bool
	Limit int
	// Words reads an event back by its bus id; nil shows titles only.
	Words  func(ctx context.Context, busID string) (Event, bool)
	Filter func(string) string // masks secrets in the words
}

// reviewScan bounds how far back one review looks for enough lines.
const reviewScan = 5000

type Linked struct {
	Item  string  `json:"item"`
	P     float64 `json:"p"`
	Title string  `json:"title"`
}

// Review is the newest decisions.
func Review(ctx context.Context, svc work.Service, st *store.Store, q ReviewQuery) ([]Reviewed, error) {
	routes, err := svc.Routes(ctx, q.Unmarked, reviewScan)
	if err != nil {
		return nil, err
	}
	out := []Reviewed{}
	for _, rt := range routes {
		if len(out) == q.Limit {
			break
		}
		if q.Joins && rt.How != work.Judged && rt.How != work.Fact {
			continue
		}
		v := Reviewed{Route: rt}
		var d Decision
		var bus string
		err := st.WorkRead(func(t *store.WorkTx) error {
			row, ok, err := t.Decision(rt.EventID)
			if err != nil {
				return err
			}
			if ok {
				v.EventAt, v.Waiting, bus = row.At, row.Waiting == 1, row.BusID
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
		if q.Words != nil && bus != "" {
			if v.Words, err = q.words(ctx, st, v, bus); err != nil {
				return nil, err
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// words are nil when the log no longer has the event.
func (q ReviewQuery) words(ctx context.Context, st *store.Store, v Reviewed, bus string) (*Words, error) {
	read := func(bus string) (Said, bool) {
		ev, ok := q.Words(ctx, bus)
		if !ok {
			return Said{}, false
		}
		mask := q.Filter
		if mask == nil {
			mask = func(s string) string { return s }
		}
		return Said{At: ev.At.Unix(), From: mask(ev.From), Where: mask(ev.Where), Text: short(mask(ev.Text), 1200)}, true
	}
	e, ok := read(bus)
	if !ok {
		return nil, nil
	}
	w := &Words{Event: e}
	var rows []store.RoutedEvent
	if err := st.WorkRead(func(t *store.WorkTx) (err error) {
		rows, err = t.RoutedOn(first(v.Chosen, v.Item), v.EventAt, false, wordsPerItem+1)
		return err
	}); err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.EventID == v.EventID {
			continue
		}
		if s, ok := read(row.BusID); ok {
			w.Item = append([]Said{s}, w.Item...)
		}
	}
	return w, nil
}
