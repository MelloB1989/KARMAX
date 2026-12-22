package ledger

import (
	"slices"
	"testing"
	"time"
)

// Snapshots list oldest first, and dropping the old ones returns their refs and keeps the rest.
func TestSnapshotsListAndDropTheOldOnes(t *testing.T) {
	t.Parallel()
	db := open(t)
	for i, task := range []string{"T1", "T1", "T2"} {
		s := Snapshot{Task: task, Agent: "agent-03", Repo: "app", Branch: "fleet/agent-03/x", Base: "main", Head: "abc",
			Ref: "refs/fleet/snap/" + task + "/" + string(rune('1'+i)), Files: 1, Added: 2, Deleted: 1, At: t0.Add(time.Duration(i) * time.Hour)}
		if _, err := db.AddSnapshot(s); err != nil {
			t.Fatal(err)
		}
	}
	tasks, err := db.SnapshotTasks()
	if err != nil || !slices.Equal(tasks, []string{"T1", "T2"}) {
		t.Fatalf("tasks = %v, %v", tasks, err)
	}
	refs, err := db.DropSnapshotsBefore("T1", t0.Add(30*time.Minute))
	if err != nil || !slices.Equal(refs, []string{"refs/fleet/snap/T1/1"}) {
		t.Fatalf("dropped %v, %v", refs, err)
	}
	left, err := db.Snapshots("T1")
	if err != nil || len(left) != 1 || left[0].Ref != "refs/fleet/snap/T1/2" || left[0].Branch != "fleet/agent-03/x" || !left[0].At.Equal(t0.Add(time.Hour)) {
		t.Fatalf("left %+v, %v", left, err)
	}
}
