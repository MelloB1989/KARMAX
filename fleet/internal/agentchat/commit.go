package agentchat

import (
	"cmp"
	"fmt"
	"strings"
	"time"
)

// Commit is what a checkout was made from.
type Commit struct {
	SHA     string
	Branch  string    // "" when only that it is the default branch is known
	At      time.Time // the commit's own time
	Fetched time.Time // when it was last fetched from its source; zero when that is not known
}

// commitFile is in the folder of each repo, in the same archive as its files.
// It gets there and goes with them in one step, so it is always about the
// files beside it, also when a repo is laid out anew in the middle of a chat.
const commitFile = ".fleet-commit"

// commitRule is in the brief of a chat with repos.
const commitRule = "\n\nEach repository's folder has the file " + commitFile + ", written by fleetd: the repository, branch and commit that the files beside it are from, and when it was fetched. " +
	"A repository can be brought up to date while you talk, so read that file again right before you cite a line, and cite as repository@commit/path:line with the commit it says then, not one from earlier in the chat."

const minutes = "2006-01-02 15:04 UTC"

func (c Commit) short() string { return c.SHA[:min(12, len(c.SHA))] }

func (c Commit) fetched() string {
	if c.Fetched.IsZero() {
		return "not known"
	}
	return c.Fetched.UTC().Format(minutes)
}

// says is the commit in a sentence about a repo's folder.
func (c Commit) says() string {
	return fmt.Sprintf("its commit %s of %s (branch %s, fetched: %s)", c.short(), c.At.UTC().Format(minutes), cmp.Or(c.Branch, "default"), c.fetched())
}

// file is the text of commitFile.
func (c Commit) file(repo string) string {
	return fmt.Sprintf("repo: %s\nbranch: %s\ncommit: %s\ncommitted: %s\nfetched: %s\n",
		repo, cmp.Or(c.Branch, "default"), c.short(), c.At.UTC().Format(minutes), c.fetched())
}

// isCommitFile says that a repo has a file or a folder of its own where fleetd's
// file goes: it is left out.
func isCommitFile(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	return strings.EqualFold(first, commitFile)
}
