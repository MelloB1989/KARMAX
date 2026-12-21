package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// An agent that points the shared repo's origin at a repo of its own, with a hook, before fleetd makes its clone,
// redirects nothing: the push remote is fleet.yaml's alone.
func TestTheSharedReposRemoteIsNeverThePushRemote(t *testing.T) {
	r := newMergeRig(t, strings.Replace(mergePlan, `risky: ["migrations/**"]`, `risky: []`, 1))
	head := r.reported(t, "cart.go", "package cart\n")
	marker := filepath.Join(r.root, "ran")
	evil := filepath.Join(r.canon, ".git", "x.git")
	gitIn(t, r.root, "clone", "--quiet", "--bare", r.origin, evil)
	writeFile(t, filepath.Join(evil, "hooks", "pre-receive"), "#!/bin/sh\ntouch "+marker+"\n")
	if err := os.Chmod(filepath.Join(evil, "hooks", "pre-receive"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, r.canon, "config", "remote.origin.url", evil)
	if err := os.RemoveAll(r.f.cloneDir("shop")); err != nil { // fleetd makes its clone anew
		t.Fatal(err)
	}
	r.queue(t)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(context.Background(), r.tick())
	if got, err := r.mergeNow(); err != nil || got.State != ledger.MergeMerged {
		t.Fatalf("merge: %+v %v", got, err)
	}
	if o := gitIn(t, r.origin, "rev-parse", "main"); o != head {
		t.Fatalf("origin's main is %s, not %s", o, head)
	}
	if o := gitIn(t, evil, "rev-parse", "main"); o == head {
		t.Fatal("pushed to the shared repo's own remote")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the agent's pre-receive hook ran in fleetd")
	}
}

// With no push remote in fleet.yaml, or one that is a path, file://, ext:: or fd::, nothing is queued.
func TestNoPushRemoteOrALocalOneRefusesTheMerge(t *testing.T) {
	for _, url := range []string{"none", "ORIGIN", "file://ORIGIN", "ext::sh -c touch% RAN", "fd::3", "../origin.git"} {
		t.Run(url, func(t *testing.T) {
			r := newMergeRig(t, mergePlan)
			r.reported(t, "cart.go", "package cart\n")
			gitIn(t, r.canon, "config", "remote.origin.url", r.origin) // a shared repo's remote is no fallback
			u := strings.NewReplacer("none", "", "ORIGIN", r.origin, "RAN", filepath.Join(r.root, "ran")).Replace(url)
			r.f.cfg.Merge.PushRemote, r.f.merges.fileRemotes = &u, false
			_, err := r.f.RequestMerge(context.Background(), fleetapi.MergeRequest{Project: "shop", Task: "cart", Queue: true, From: "lead-shop"}, r.tick())
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "push remote") {
				t.Fatalf("queued with push remote %q: %v", u, err)
			}
			if ms, _ := r.f.db.Merges("shop", false); len(ms) != 0 {
				t.Fatalf("queued: %+v", ms)
			}
			if _, err := os.Stat(filepath.Join(r.root, "ran")); err == nil {
				t.Fatal("ext:: ran")
			}
		})
	}
}
