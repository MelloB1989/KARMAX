package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

// A ledger from before the assistant's numbers and the build hosts, from either one alone and from both opens, and
// keeps what it has.
func TestALedgerFromBeforeTheAssistantOrTheBuildHostsOpens(t *testing.T) {
	now := time.Now()
	for name, drop := range map[string]string{
		"before both":          `DROP TABLE assistant_approvals; DROP TABLE build_hosts; DROP TABLE fleet_id`,
		"with the assistant":   `DROP TABLE build_hosts; DROP TABLE fleet_id`,
		"with the build hosts": `DROP TABLE assistant_approvals`,
		"with both":            ``,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fleet.db")
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			number, err := db.AssistantNumber("p1", now)
			if err != nil {
				t.Fatal(err)
			}
			id, err := db.FleetID()
			if err != nil {
				t.Fatal(err)
			}
			if err := db.AddBuildHost(BuildHost{Name: "b1", Spec: "{}", Until: now.Add(time.Hour), Added: now}); err != nil {
				t.Fatal(err)
			}
			if err := db.OpenTask("t1", "agent-01", "operator", now); err != nil {
				t.Fatal(err)
			}
			if _, err := db.sql.Exec(drop); err != nil {
				t.Fatal(err)
			}
			db.Close()
			for range 2 { // and once more, now that it has both
				if db, err = Open(path); err != nil {
					t.Fatal(err)
				}
				if n, err := db.AssistantNumber("p1", now); err != nil || n != number {
					t.Errorf("the assistant's number: %d, want %d, %v", n, number, err)
				}
				got, err := db.FleetID()
				if err != nil || (name == "with the build hosts" || name == "with both") != (got == id) {
					t.Errorf("the fleet's id: %q, was %q, %v", got, id, err)
				}
				id = got
				if name == "before both" || name == "with the assistant" {
					name = "with both"
					if err := db.AddBuildHost(BuildHost{Name: "b1", Spec: "{}", Until: now.Add(time.Hour), Added: now}); err != nil {
						t.Error(err)
					}
				}
				var tasks, hosts int
				if err := db.sql.QueryRow(`SELECT (SELECT COUNT(*) FROM tasks), (SELECT COUNT(*) FROM build_hosts)`).Scan(&tasks, &hosts); err != nil || tasks != 1 || hosts != 1 {
					t.Errorf("%d tasks, %d hosts, %v", tasks, hosts, err)
				}
				db.Close()
			}
		})
	}
}
