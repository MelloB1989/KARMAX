package memroute

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
)

// Config is the `memory_routing:` block.
type Config struct {
	// Organisation names the sources that are the organisation's, such as
	// "github:example", and the boundary whose shared section they go to.
	Organisation map[string]string `yaml:"organisation"`
	Thresholds   Thresholds        `yaml:"thresholds"`
}

// Kept is a fact as the code without routing kept it.
type Kept struct {
	Mode, Namespace, Handle string
	FactHash                string   // never its words
	Was                     Audience // who could read it there
	Source                  any      // where it came from, written as JSON
	At                      time.Time
}

// Row is the record of a decision.
func Row(k Kept, d Decision) (store.MemoryRouteRow, error) {
	src, err := json.Marshal(k.Source)
	if err != nil {
		return store.MemoryRouteRow{}, err
	}
	dec, err := json.Marshal(d)
	if err != nil {
		return store.MemoryRouteRow{}, err
	}
	return store.MemoryRouteRow{ID: uuid.NewString(), At: k.At.UnixMilli(), Mode: k.Mode, Namespace: k.Namespace, Handle: k.Handle,
		Fact: k.FactHash, Audience: string(d.Audience), Layer: string(d.Layer), Was: string(k.Was), Source: string(src), Decision: string(dec)}, nil
}

// Close is a decision near the threshold for sharing.
type Close struct {
	ID       string
	Audience Audience
	Distance float64
	Reason   string
}

// Report counts recorded decisions.
type Report struct {
	Total, Disagree, Suggested, Unsure, Unreadable int
	ByAudience, ByLayer, Changes                   map[string]int
	Closest                                        []Close
}

// Count makes the report, with the closest cases to the shared threshold.
func Count(rows []store.MemoryRouteRow, th Thresholds, closest int) Report {
	th = th.WithDefaults()
	r := Report{ByAudience: map[string]int{}, ByLayer: map[string]int{}, Changes: map[string]int{}}
	for _, row := range rows {
		r.Total++
		r.ByAudience[row.Audience]++
		r.ByLayer[row.Layer]++
		if row.Was != row.Audience {
			r.Disagree++
			r.Changes[row.Was+" -> "+row.Audience]++
		}
		var d Decision
		if json.Unmarshal([]byte(row.Decision), &d) != nil {
			r.Unreadable++
			continue
		}
		if d.Suggested {
			r.Suggested++
		}
		if d.Unsure {
			r.Unsure++
		}
		if p, ok := d.Probabilities["audience."+OptOrganisation]; ok {
			r.Closest = append(r.Closest, Close{row.ID, d.Audience, math.Abs(p - th.Shared), d.Reason})
		}
	}
	slices.SortStableFunc(r.Closest, func(a, b Close) int {
		switch {
		case a.Distance < b.Distance:
			return -1
		case a.Distance > b.Distance:
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	r.Closest = r.Closest[:min(len(r.Closest), max(closest, 0))]
	return r
}

// Print writes the report for a person.
func (r Report) Print(w io.Writer) {
	fmt.Fprintf(w, "%d decisions: %d differ from where the fact was kept, %d suggested for sharing, %d unsure\n", r.Total, r.Disagree, r.Suggested, r.Unsure)
	if r.Unreadable > 0 {
		fmt.Fprintf(w, "%d records could not be read and are only partly counted\n", r.Unreadable)
	}
	for _, part := range []struct {
		title string
		n     map[string]int
	}{{"by audience", r.ByAudience}, {"by layer", r.ByLayer}, {"was -> would be", r.Changes}} {
		if len(part.n) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s\n", part.title)
		keys := make([]string, 0, len(part.n))
		for k := range part.n {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "  %-28s %d\n", k, part.n[k])
		}
	}
	if len(r.Closest) > 0 {
		fmt.Fprintln(w, "\nclosest to the threshold for sharing")
		for _, c := range r.Closest {
			fmt.Fprintf(w, "  %s  %.3f away  %s  %s\n", c.ID, c.Distance, c.Audience, c.Reason)
		}
	}
}

// Explain writes one recorded decision for a person.
func Explain(w io.Writer, r store.MemoryRouteRow) error {
	var d Decision
	if err := json.Unmarshal([]byte(r.Decision), &d); err != nil {
		return fmt.Errorf("decision %s cannot be read: %w", r.ID, err)
	}
	fmt.Fprintf(w, "%s  %s  (%s)\n  memory:   %s\n  for:      %s", r.ID, time.UnixMilli(r.At).Format(time.DateTime), r.Mode, r.Handle, d.Audience)
	if to := strings.Join(d.Members, ", ") + d.Boundary; to != "" {
		fmt.Fprintf(w, " (%s)", to)
	}
	fmt.Fprintf(w, "\n  kept for: %s\n  layer:    %s\n  reason:   %s\n", r.Was, d.Layer, d.Reason)
	if d.Suggested {
		fmt.Fprintln(w, "  suggested for sharing; only a person may do that")
	}
	keys := make([]string, 0, len(d.Probabilities))
	for k := range d.Probabilities {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "  %-28s %.2f\n", k, d.Probabilities[k])
	}
	fmt.Fprintf(w, "  source:   %s\n", r.Source)
	return nil
}
