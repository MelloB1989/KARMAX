package memory

import (
	"cmp"
	"slices"
	"time"
)

// One order for equal results. The same question must bring back the same
// memories, so whatever scores alike comes newest first, then by id, never as
// a map or a store happened to list it.

func newestFirst(aAt, bAt time.Time, aID, bID string) int {
	return cmp.Or(bAt.Compare(aAt), cmp.Compare(aID, bID))
}

func byNewest(a, b MemoryEntry) int { return newestFirst(EventTime(a), EventTime(b), a.ID, b.ID) }

// byScore orders results KARMAX scored itself.
func byScore(a, b SearchResult) int {
	return cmp.Or(cmp.Compare(b.Score, a.Score), byNewest(a.Entry, b.Entry))
}

// settleTies orders neighbours with one score in a store's own ranking and
// leaves the rest of it alone: a store ranks by more than the score it
// reports. Results without scores are ranked by their order only.
func settleTies(rs []SearchResult) {
	for i := 0; i < len(rs); {
		j := i + 1
		for j < len(rs) && rs[j].Score == rs[i].Score {
			j++
		}
		if rs[i].Score != 0 {
			slices.SortStableFunc(rs[i:j], byScore)
		}
		i = j
	}
}
