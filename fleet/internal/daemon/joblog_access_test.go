package daemon

import (
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func TestAJobLogIsReadByItsAgentTheProjectsLeadAndTheOperatorOnly(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", Lead: "agent-09"}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddJob(ledger.Job{ID: "job-1", Project: "shop", Agent: "agent-03", Kind: "check", Cmd: "make test", Queued: t0}); err != nil {
		t.Fatal(err)
	}
	for viewer, ok := range map[string]bool{"": true, "agent-03": true, "agent-09": true, "agent-05": false} {
		err := f.MayReadJob("job-1", viewer)
		if ok != (err == nil) || !ok && !errors.Is(err, ErrForbidden) {
			t.Errorf("viewer %q: err = %v", viewer, err)
		}
	}
}
