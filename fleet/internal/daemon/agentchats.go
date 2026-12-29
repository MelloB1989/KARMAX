package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// AgentChats is the chats with agents, nil when there are none (no tailnet).
func (f *Fleet) AgentChats() *agentchat.Manager { return f.chats }

// SetAgentChats has m run its chats on this fleet's agents, host being each
// one's container. A chat takes no slot: it says nothing to the agent's state.
func (f *Fleet) SetAgentChats(m *agentchat.Manager, host func(agent string) agentchat.Host) error {
	m.Host, m.Free, m.Archive, m.DB = host, f.chatFree, f.chatArchive, f.db
	m.Allows = f.chatAllows
	m.Here, m.About = func() []string { return ChatRepos(f.cfg.Code) }, f.chatAbout
	m.Stale = f.staleFrom
	if m.Mask == nil {
		m.Mask = f.AgentWatch().Masker
	}
	m.Fetch, m.Floor = f.chatFetch, f.cfg.ChatFetch.FloorBytes()
	m.Pool, m.Lend, m.Sessions = f.chatPool, f.chatLend, filepath.Join(f.cfg.StateDir, "chat-sessions")
	if m.Log == nil {
		m.Log = func(format string, args ...any) { f.Log(format, args...) }
	}
	if err := m.Load(); err != nil {
		return err
	}
	f.chats = m
	return nil
}

// chatFree is why an agent takes no chat's turn now; held when that is its
// account's quota.
func (f *Fleet) chatFree(agent string) (why string, held bool) {
	if _, ok := f.cfg.Agents[agent]; !ok {
		return "the agent is not in the fleet", false
	}
	st := f.State(agent)
	switch {
	case !st.SignedOut.IsZero():
		return "the agent's account is signed out and needs a login", false
	case st.Phase == reconcile.Cooling || st.Low || st.Reserved:
		return "the agent's account is held back for its quota", true
	case st.Phase == reconcile.Disabled || st.Phase == reconcile.Down || st.Phase == reconcile.Unreachable || !st.UnreachableSince.IsZero():
		return "the agent is not up", false
	}
	return "", false
}

// maxCheckout bounds a repo's files in a chat.
const maxCheckout = 512 << 20

// chatSource is where a repo's files are read from for a chat: the code
// folder, else fleetd's own clone. still says that it was the same repo all
// along, and done that it is not needed any more.
func (f *Fleet) chatSource(ctx context.Context, repo string) (dir string, at agentchat.Commit, still func() error, done func(), err error) {
	still, done = func() error { return nil }, func() {}
	if f.inCode(repo) {
		r, err := openChatRepo(f.cfg.Code, repo)
		if err != nil {
			return "", at, still, done, err
		}
		if err := r.noLinks(repo); err != nil {
			return "", at, still, done, err
		}
		still = func() error { return r.still(f.cfg.Code, repo) }
		at, err = headOf(ctx, r.dir, "refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main")
		if err == nil {
			at.Fetched = fetchedInCode(r.dir, at)
		}
		return r.dir, at, still, done, err
	}
	if dir, done = f.useFetched(repo); dir == "" {
		return "", at, still, done, fmt.Errorf("repo %q is not here", repo)
	}
	fi, serr := os.Stat(filepath.Join(dir, fetchedAt)) // before the commit is read: a fetch meanwhile never makes it look newer
	if at, err = headOf(ctx, dir, "refs/heads/main"); serr == nil {
		at.Fetched = fi.ModTime()
	}
	at.Branch = "" // the clone calls it main, whatever its source does
	return dir, at, still, done, err
}

// fetchedInCode is when git last fetched, if it fetched this very commit of this
// very branch then; else the zero time: another branch's fetch says nothing of
// this one, also when both are at the same commit.
func fetchedInCode(dir string, at agentchat.Commit) time.Time {
	name := filepath.Join(dir, ".git", "FETCH_HEAD")
	fi, err := os.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 4<<20 {
		return time.Time{}
	}
	b, err := os.ReadFile(name)
	if err != nil {
		return time.Time{}
	}
	for l := range strings.Lines(string(b)) { // <commit> TAB [not-for-merge] TAB branch '<name>' of <source>
		if p := strings.SplitN(l, "\t", 3); len(p) == 3 && p[0] == at.SHA && strings.HasPrefix(p[2], "branch '"+at.Branch+"' of ") {
			return fi.ModTime()
		}
	}
	return time.Time{}
}

// headOf is the commit of the first of refs that is there.
func headOf(ctx context.Context, dir string, refs ...string) (at agentchat.Commit, err error) {
	var when, ref string
	for _, ref = range refs {
		if when, err = runGit(ctx, dir, "log", "-1", "--format=%ct %H", "--end-of-options", ref); err == nil {
			break
		}
	}
	if err != nil {
		return at, err
	}
	when, at.SHA, _ = strings.Cut(strings.TrimSpace(when), " ")
	s, err := strconv.ParseInt(when, 10, 64)
	if err != nil {
		return at, fmt.Errorf("git log: %w", err)
	}
	at.At = time.Unix(s, 0)
	if full, err := runGit(ctx, dir, "rev-parse", "--symbolic-full-name", ref); err == nil {
		full = strings.TrimPrefix(strings.TrimSpace(full), "refs/heads/")
		at.Branch = strings.TrimPrefix(full, "refs/remotes/origin/")
	}
	return at, nil
}

// chatArchive writes the files of a repo's default branch as it was last
// fetched, as git has them: no history, nothing that is not committed.
func (f *Fleet) chatArchive(ctx context.Context, repo string, w io.Writer) (at agentchat.Commit, err error) {
	dir, at, still, done, err := f.chatSource(ctx, repo)
	defer done()
	if err != nil {
		return at, err
	}
	if err := gitArchive(ctx, dir, at.SHA, w); err != nil {
		return at, err
	}
	return at, still()
}

func gitArchive(ctx context.Context, dir, sha string, w io.Writer) error {
	cmd, err := gitCommand(ctx, dir, nil, "archive", "--format=tar", sha)
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &atMost{w: w, left: maxCheckout}, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git archive: %w: %.300s", err, stderr.String())
	}
	return nil
}

type atMost struct {
	w    io.Writer
	left int64
}

func (a *atMost) Write(b []byte) (int, error) {
	if a.left -= int64(len(b)); a.left < 0 {
		return 0, fmt.Errorf("over %d bytes", maxCheckout)
	}
	return a.w.Write(b)
}
