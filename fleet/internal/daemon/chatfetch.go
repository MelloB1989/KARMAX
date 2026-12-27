package daemon

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/hostfiles"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// The repos that a chat opens and that are not in the code folder: a shallow
// bare clone of each in fleetd's state folder, made when one is first asked
// for. None ever goes into the code folder, which every agent sees.

const (
	fetchTime  = 10 * time.Minute
	fetchFresh = 10 * time.Minute // an older one is fetched again as it is opened
	fetchWait  = 25 * time.Second // a chat waits so long for the first
	againWait  = 10 * time.Second // and so long for a newer one
	fetchSorry = time.Minute      // why it failed is the answer for so long
	staleAfter = 24 * time.Hour   // the list then says how old a clone is
	maxFetched = 2 << 30          // of one repo

	// fetchedMark is in every folder that fleetd made here, from its first
	// moment: what has none is never removed. Its time is that of the last use.
	fetchedMark = "fleetd-made-this"
	fetchedAt   = "fleetd-fetched" // its time is that of the last fetch
)

// chatFetches are the fetches that run, one at a time.
type chatFetches struct {
	one     sync.Mutex // held by the one that runs
	mu      sync.Mutex
	running map[string]*fetching
	failed  map[string]*fetching
	using   map[string]int // repos that are being read

	look time.Duration          // how often a fetch is looked at; less in tests
	free func(dir string) int64 // hostfiles.Free but in tests
}

type fetching struct {
	done chan struct{}
	err  error
	at   time.Time
}

func (f *Fleet) fetchedDir() string { return filepath.Join(f.cfg.StateDir, "chat-repos") }

// madeHere says that a folder of fetchedDir is one of fleetd's making.
func madeHere(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return false
	}
	fi, err = os.Lstat(filepath.Join(dir, fetchedMark))
	return err == nil && fi.Mode().IsRegular()
}

// fetched is the clone of a repo, "" when there is none.
func (f *Fleet) fetched(repo string) string {
	if dir := filepath.Join(f.fetchedDir(), repo+".git"); custom.PlainRepo(repo) && madeHere(dir) {
		return dir
	}
	return ""
}

// inCode says that the code folder has something by a repo's name: that is then the repo, whatever it is.
func (f *Fleet) inCode(repo string) bool {
	_, err := os.Lstat(filepath.Join(f.cfg.Code, repo))
	return !errors.Is(err, fs.ErrNotExist)
}

// useFetched has a repo's clone stay until done.
func (f *Fleet) useFetched(repo string) (dir string, done func()) {
	c := &f.chatFetches
	c.mu.Lock()
	defer c.mu.Unlock()
	if dir = f.fetched(repo); dir == "" {
		return "", func() {}
	}
	if c.using == nil {
		c.using = map[string]int{}
	}
	c.using[repo]++
	now := time.Now()
	_ = os.Chtimes(filepath.Join(dir, fetchedMark), now, now)
	return dir, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.using[repo]--
	}
}

// chatFetch is agentchat.Manager's Fetch. ctx is not the request's: a fetch
// goes on when the chat no longer waits for it.
func (f *Fleet) chatFetch(ctx context.Context, repo string) error {
	if f.inCode(repo) {
		return nil
	}
	conf, c := f.cfg.ChatFetch, &f.chatFetches
	have := f.fetched(repo)
	if have != "" {
		if fi, err := os.Stat(filepath.Join(have, fetchedAt)); err == nil && time.Since(fi.ModTime()) < fetchFresh {
			return nil
		}
	}
	if conf.URL == "" || !custom.PlainRepo(repo) {
		if have != "" {
			return nil
		}
		return errors.New("it is not in the code folder, and fleet.yaml has no chat_fetch")
	}
	c.mu.Lock()
	r := c.running[repo]
	if last := c.failed[repo]; r == nil && last != nil && time.Since(last.at) < fetchSorry {
		r = last
	}
	if r == nil {
		r = &fetching{done: make(chan struct{})}
		if c.running == nil {
			c.running, c.failed = map[string]*fetching{}, map[string]*fetching{}
		}
		c.running[repo] = r
		go func() {
			err := f.fetchRepo(ctx, repo)
			c.mu.Lock()
			defer c.mu.Unlock()
			delete(c.running, repo)
			delete(c.failed, repo)
			if r.err, r.at = err, time.Now(); err != nil {
				c.failed[repo] = r
				f.Log("chat: repo %s is not fetched: %v", repo, err)
			}
			close(r.done)
		}()
	}
	c.mu.Unlock()
	wait := fetchWait
	if have != "" {
		wait = againWait
	}
	select {
	case <-r.done:
		if r.err != nil && have == "" {
			return r.err
		}
		return nil // the older one will do
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		if have != "" {
			return nil
		}
		return agentchat.ErrFetching
	}
}

// fetchRepo makes a repo's clone, or brings it up to date.
func (f *Fleet) fetchRepo(ctx context.Context, repo string) error {
	c, conf := &f.chatFetches, f.cfg.ChatFetch
	c.one.Lock()
	defer c.one.Unlock()
	ctx, cancel := context.WithTimeout(ctx, fetchTime)
	defer cancel()
	base := f.fetchedDir()
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	for _, left := range f.leftovers() {
		_ = os.RemoveAll(left)
	}
	if err := f.fetchRoom(); err != nil {
		return err
	}
	src := conf.Of(repo)
	proto, err := safegit.URLProtocol(src)
	if err != nil && f.merges.fileRemotes && filepath.IsAbs(src) {
		proto, err = "file", nil
	}
	if err != nil {
		return err
	}
	var env []string
	token, err := f.fetchToken()
	if err != nil {
		return err
	}
	user := cmp.Or(conf.TokenUser, "x-access-token")
	if token != "" {
		env = safegit.TokenEnv(src, user, token)
	}
	to := filepath.Join(base, repo+".git")
	dir, fresh := f.fetched(repo), false
	anew := dir != "" && unlock(dir) // the old one serves until the new one is whole
	if anew {
		f.Log("chat: the clone of repo %s has a lock that nobody holds: it is made anew", repo)
		dir = ""
	}
	if dir == "" {
		if _, err := os.Lstat(to); err == nil && !anew {
			return fmt.Errorf("%s is there, and fleetd did not make it", to)
		}
		if dir, err = os.MkdirTemp(base, ".new-"); err != nil {
			return err
		}
		fresh = true
		if err := os.WriteFile(filepath.Join(dir, fetchedMark), []byte("a repo that chats open; fleetd removes it when it needs the room\n"), 0o600); err != nil {
			return err
		}
		if err := f.makeClone(ctx, dir); err != nil {
			return err
		}
	}
	gctx, stop := context.WithCancelCause(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		f.watchFetch(gctx, stop, repo, dir)
	}()
	args := append(append(only(proto), hardened...), "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--depth=1", "--upload-pack=git-upload-pack", "--end-of-options", src, "+HEAD:refs/heads/main")
	_, err = runGitEnv(gctx, dir, env, args...)
	why := context.Cause(gctx)
	stop(nil)
	<-watched
	if err == nil {
		err = f.fits(repo, dir)
	} else if why != nil {
		err = why
	}
	if err != nil {
		if fresh {
			_ = os.RemoveAll(dir)
		} else if errors.Is(err, agentchat.ErrTooBig) { // it grew with each fetch: the next begins anew
			f.dropFetched(repo)
		}
		return hide(err, token, base64.StdEncoding.EncodeToString([]byte(user+":"+token)))
	}
	if err := os.WriteFile(filepath.Join(dir, fetchedAt), nil, 0o600); err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(dir, fetchedAt), now, now); err != nil {
		return err
	}
	if !fresh {
		return nil
	}
	if anew && !f.dropFetched(repo) {
		_ = os.RemoveAll(dir)
		return errors.New("its clone is being read, and is made anew the next time")
	}
	return os.Rename(dir, to)
}

// hide takes a token out of what an error says.
func hide(err error, secrets ...string) error {
	text := err.Error()
	for _, s := range secrets {
		if s != "" && secrets[0] != "" {
			text = strings.ReplaceAll(text, s, "[token]")
		}
	}
	if text == err.Error() {
		return err
	}
	return errors.New(text)
}

// gitLocks are the files by which git keeps another git out of a bare clone.
var gitLocks = []string{"HEAD.lock", "config.lock", "packed-refs.lock", "shallow.lock", "refs/heads/main.lock"}

// unlock takes away the locks that a git left in a clone when it was killed or
// the power went, which would keep it as it is for ever. A git that outlived
// its fleetd may still hold a younger one. It says whether an old lock is left
// that is none of the known ones. The one lock is held.
func unlock(dir string) (stuck bool) {
	old := func(p string) bool {
		fi, err := os.Lstat(p)
		return err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > fetchTime
	}
	for _, l := range gitLocks {
		if p := filepath.Join(dir, l); old(p) && os.Remove(p) != nil {
			stuck = true
		}
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".lock") && old(p) {
			stuck = true
		}
		return nil
	})
	return stuck
}

// staleFrom is when a clone that chats still open was last fetched, if every
// try has failed for a day; else the zero time.
func (f *Fleet) staleFrom(repo string) time.Time {
	c := &f.chatFetches
	c.mu.Lock()
	defer c.mu.Unlock()
	if f.inCode(repo) || c.failed[repo] == nil {
		return time.Time{}
	}
	fi, err := os.Stat(filepath.Join(f.fetchedDir(), repo+".git", fetchedAt))
	if err != nil || time.Since(fi.ModTime()) < staleAfter {
		return time.Time{}
	}
	return fi.ModTime()
}

// fetchToken is the token that chat_fetch names, "" for none.
func (f *Fleet) fetchToken() (string, error) {
	conf := f.cfg.ChatFetch
	if conf.TokenEnv != "" {
		if t := strings.TrimSpace(os.Getenv(conf.TokenEnv)); t != "" {
			return t, nil
		}
		return "", fmt.Errorf("chat_fetch: %s, its token's variable, is empty", conf.TokenEnv)
	}
	if conf.TokenFile == "" {
		return "", nil
	}
	h, err := os.OpenFile(conf.TokenFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("chat_fetch: token_file: %w", err)
	}
	defer h.Close()
	if fi, err := h.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("chat_fetch: token_file %s: want a file that its owner alone can read (chmod 600)", conf.TokenFile)
	}
	b, err := io.ReadAll(io.LimitReader(h, 4096))
	t := strings.TrimSpace(string(b))
	if err != nil || t == "" || strings.ContainsAny(t, "\r\n") {
		return "", fmt.Errorf("chat_fetch: token_file %s: want one line with the token", conf.TokenFile)
	}
	return t, nil
}

// leftovers are the folders of fetches and removals that never ended. The one lock is held.
func (f *Fleet) leftovers() (out []string) {
	ents, _ := os.ReadDir(f.fetchedDir())
	for _, e := range ents {
		dir := filepath.Join(f.fetchedDir(), e.Name())
		if (strings.HasPrefix(e.Name(), ".new-") || strings.HasPrefix(e.Name(), ".old-")) && madeHere(dir) {
			out = append(out, dir)
		}
	}
	return out
}

// fetchRoom says whether the disk has what must stay free.
func (f *Fleet) fetchRoom() error {
	free := hostfiles.Free
	if f.chatFetches.free != nil {
		free = f.chatFetches.free
	}
	if n := free(f.fetchedDir()); n >= 0 && n < f.cfg.ChatFetch.FloorBytes() {
		return fmt.Errorf("%w: %d MB are free, and %d stay so (chat_fetch.floor)", agentchat.ErrNoRoom, n>>20, f.cfg.ChatFetch.FloorBytes()>>20)
	}
	return nil
}

// watchFetch ends a fetch that takes more room than there is.
func (f *Fleet) watchFetch(ctx context.Context, stop context.CancelCauseFunc, repo, dir string) {
	t := time.NewTicker(cmp.Or(f.chatFetches.look, time.Second))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := f.fetchRoom()
		if err == nil {
			err = f.fits(repo, dir)
		}
		if err != nil {
			stop(err)
			return
		}
	}
}

// fits has all the clones be within the limit with this one, dir, among them.
func (f *Fleet) fits(repo, dir string) error {
	size, limit := diskOf(dir), f.cfg.ChatFetch.LimitBytes()
	if most := min(limit, maxFetched); size > most {
		return fmt.Errorf("%w: it takes more than %d MB", agentchat.ErrTooBig, most>>20)
	}
	type clone struct {
		repo string
		size int64
		used time.Time
	}
	var all []clone
	ents, err := os.ReadDir(f.fetchedDir())
	if err != nil {
		return err
	}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".git")
		d := f.fetched(name)
		if !ok || name == repo || d == "" {
			continue
		}
		fi, err := os.Lstat(filepath.Join(d, fetchedMark))
		if err != nil {
			continue
		}
		x := clone{name, diskOf(d), fi.ModTime()}
		size += x.size
		all = append(all, x)
	}
	slices.SortFunc(all, func(a, b clone) int { return a.used.Compare(b.used) })
	for _, x := range all {
		if size <= limit {
			return nil
		}
		if f.dropFetched(x.repo) {
			f.Log("chat: the clone of repo %s, unused since %s, is removed for %s (chat_fetch.limit)", x.repo, x.used.UTC().Format(time.DateTime), repo)
			size -= x.size
		}
	}
	if size > limit {
		return fmt.Errorf("%w: the other clones are in use, and all may take %d MB (chat_fetch.limit)", agentchat.ErrNoRoom, limit>>20)
	}
	return nil
}

// dropFetched removes a clone that nobody reads, if fleetd made it.
func (f *Fleet) dropFetched(repo string) bool {
	c := &f.chatFetches
	c.mu.Lock()
	dir := f.fetched(repo)
	if dir == "" || c.using[repo] > 0 {
		c.mu.Unlock()
		return false
	}
	// Under another name first, with its mark: nobody finds half of it, and
	// what a restart leaves of it is found.
	old := filepath.Join(f.fetchedDir(), fmt.Sprintf(".old-%s-%d", repo, time.Now().UnixNano()))
	err := os.Rename(dir, old)
	c.mu.Unlock()
	if err != nil {
		return false
	}
	return os.RemoveAll(old) == nil
}

// diskOf is how many bytes the files below a folder have; no link is followed.
func diskOf(dir string) (n int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
