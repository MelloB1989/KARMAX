package store

import (
	"fmt"
	"strings"
)

// RefsNamed returns the refs of one kind whose key is ref, or ends in "/"+tail
// when tail is set, newest first and at most limit. Case is ignored. Memory
// uses it to find the work item a note speaks of (KARMAX_MEMORY_LIVE).
func (t *WorkTx) RefsNamed(kind, ref, tail string, limit int) ([]WorkRefRow, error) {
	q := `SELECT ` + workRefCols + ` FROM work_refs WHERE kind = ? AND (LOWER(ref) = ?`
	args := []any{kind, strings.ToLower(ref)}
	if tail != "" {
		q += ` OR LOWER(ref) LIKE ?`
		args = append(args, "%/"+strings.ToLower(tail))
	}
	q += fmt.Sprintf(`) ORDER BY rev DESC LIMIT %d`, max(limit, 1))
	rows, err := t.q.Query(q, args...)
	return workRows(rows, err, scanWorkRef)
}
