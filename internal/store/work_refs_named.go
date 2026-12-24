package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// WorkStateQuery asks what trackers told the record about some refs.
type WorkStateQuery struct {
	PRs   []string // keys of pull requests and issues, in full
	Tasks []string // the last part of ticket keys, whatever tracker comes before
	// Unless All, only refs of Boundary and events of Audience are read.
	All                bool
	Boundary, Audience string
}

// WorkStateRow is one ref asked for and one settled event of its item that may
// carry a tracker's state. A ref without such an event has one row, EventID "".
type WorkStateRow struct {
	Boundary, Kind, Ref               string
	EventID, What, Outcome, EventRefs string
	At                                int64
}

// workStateRows is more than the items of one read have; past it the answer
// would be cut, so it is none.
const workStateRows = 2000

// WorkStates answers q in one query, the oldest event first. It never waits
// beyond ctx, not for the store's lock either.
func (s *Store) WorkStates(ctx context.Context, q WorkStateQuery) ([]WorkStateRow, error) {
	var named []string
	var args []any
	on := ""
	if !q.All {
		on = ` AND e.audience = ?`
		args = append(args, q.Audience)
	}
	in := func(kind, expr string, keys []string) {
		named = append(named, `(r.kind = ? AND `+expr+` IN (`+marks(len(keys))+`))`)
		args = append(args, kind)
		for _, k := range keys {
			args = append(args, k)
		}
	}
	if len(q.PRs) > 0 {
		in("pr", `LOWER(r.ref)`, lowered(q.PRs, ""))
	}
	tails := map[int][]string{}
	for _, t := range lowered(q.Tasks, "/") {
		tails[len(t)] = append(tails[len(t)], t)
	}
	for n, keys := range tails {
		in("task", fmt.Sprintf(`LOWER(SUBSTR(r.ref, LENGTH(r.ref) - %d))`, n-1), keys)
	}
	if len(named) == 0 {
		return nil, nil
	}
	where := `(` + strings.Join(named, ` OR `) + `)`
	if !q.All {
		where += ` AND r.boundary = ?`
		args = append(args, q.Boundary)
	}
	for !s.mu.TryRLock() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	defer s.mu.RUnlock()
	rows, err := s.db.QueryContext(ctx, s.sqlFor(`SELECT r.boundary, r.kind, r.ref, COALESCE(e.event_id, ''), COALESCE(e.what, ''),
			COALESCE(e.outcome, ''), COALESCE(e.refs, ''), COALESCE(e.at, 0)
		FROM work_refs r LEFT JOIN work_events e ON e.item_id = r.item_id AND e.how <> 'unsure'
			AND (e.what LIKE 'github %' OR e.what LIKE 'jira %' OR e.what LIKE 'youtrack %')
			AND e.what NOT LIKE 'github comment %' AND e.what NOT LIKE 'jira comment %' AND e.what NOT LIKE 'youtrack comment %'`+on+`
		WHERE `+where+fmt.Sprintf(` ORDER BY e.at, e.placed, e.event_id LIMIT %d`, workStateRows+1)), args...)
	out, err := workRows(rows, err, func(r *WorkStateRow) []any {
		return []any{&r.Boundary, &r.Kind, &r.Ref, &r.EventID, &r.What, &r.Outcome, &r.EventRefs, &r.At}
	})
	if err == nil && len(out) > workStateRows {
		err = fmt.Errorf("store: more than %d events for one read", workStateRows)
	}
	return out, err
}

func lowered(keys []string, before string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = before + strings.ToLower(k)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
