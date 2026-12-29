package agentchat

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

// What a chat is told, and the file beside the files, name the commit that the
// files are of, also when the repo moved on in the middle of the chat.
func TestTheCommitIsTheOneOfTheFiles(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api")
	now := Commit{SHA: testSHA, Branch: "trunk", At: time.Unix(1700000000, 0), Fetched: time.Unix(1700003600, 0)}
	r.Archive = func(_ context.Context, _ string, w io.Writer) (Commit, error) {
		at := now
		return at, oneFile(w, "x", "text of "+at.SHA)
	}
	whole := func() map[string]string {
		var b bytes.Buffer
		if _, err := r.checkout(t.Context(), "api", nil, &b); err != nil {
			t.Fatal(err)
		}
		return inTar(&b)
	}
	id := r.open("ada", "hi")
	r.step(1)
	const said = "its commit 0123456789ab of 2023-11-14 22:13 UTC (branch trunk, fetched: 2023-11-14 23:13 UTC)"
	if got := r.ask(id, "api"); !strings.Contains(got, "as it was at "+said+". Read") {
		t.Error(got)
	}
	if got, want := whole()["cwd/api/"+commitFile], "repo: api\nbranch: trunk\ncommit: 0123456789ab\ncommitted: 2023-11-14 22:13 UTC\nfetched: 2023-11-14 23:13 UTC\n"; got != want {
		t.Errorf("%q", got)
	}
	if got := r.ask(id, "api"); !strings.Contains(got, "its file "+commitFile+" says at which commit") {
		t.Error(got)
	}
	now = Commit{SHA: "fedcba9876543210fedcba9876543210fedcba98", At: now.At}
	files := whole()
	if about := files["cwd/api/"+commitFile]; !strings.Contains(about, "branch: default\ncommit: fedcba987654\n") || !strings.Contains(about, "fetched: not known\n") ||
		files["cwd/api/x"] != "text of "+now.SHA {
		t.Errorf("after a refresh: %q", files)
	}
}

// A repo cannot say by a file of its own which commit it is at.
func TestARepoDoesNotNameItsOwnCommit(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.Archive = func(_ context.Context, _ string, w io.Writer) (Commit, error) {
		for _, n := range []string{commitFile, "./" + commitFile, strings.ToUpper(commitFile), commitFile + "/config", strings.ToUpper(commitFile) + "/a/b"} {
			if err := oneFile(w, n, "commit: made-up"); err != nil {
				return Commit{}, err
			}
		}
		return Commit{SHA: testSHA}, nil
	}
	var b bytes.Buffer
	if _, err := r.checkout(t.Context(), "web", nil, &b); err != nil {
		t.Fatal(err)
	}
	if files := inTar(&b); len(files) != 1 || !strings.Contains(files["cwd/web/"+commitFile], "commit: 0123456789ab\n") {
		t.Errorf("%q", files)
	}
}

// The brief names the commit of each repo that is there from the start, and the
// rule how to cite; a chat without repos has neither.
func TestTheBriefNamesTheCommit(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web")
	h := &keepsBrief{repoHost: r.hs["a1"]}
	p := r.conf.Profiles["help"]
	if err := r.prepare(t.Context(), h, Turn{Chat: "c"}, p, "Hello."); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.brief, "The folder web has the repository web as it was at its commit 0123456789ab of 2023-11-14") || strings.Count(h.brief, commitRule) != 1 {
		t.Error(h.brief)
	}
	p.Repos, p.MoreRepos.Names = nil, nil
	if err := r.prepare(t.Context(), h, Turn{Chat: "c"}, p, "Hello."); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.brief, commitFile) {
		t.Error(h.brief)
	}
}

type keepsBrief struct {
	*repoHost
	brief string
}

func (h *keepsBrief) Prepare(_ context.Context, _ string, _ int, r io.Reader) error {
	h.brief = inTar(r)["brief.md"]
	return nil
}
