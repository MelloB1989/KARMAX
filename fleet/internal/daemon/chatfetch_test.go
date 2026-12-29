package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
)

// newFetches is a fleet whose chat_fetch is a folder of repos.
func newFetches(t *testing.T, repos ...string) (f *Fleet, from string) {
	t.Helper()
	f, _, _ = newFleet(t)
	f.cfg.Code, f.cfg.StateDir, from = t.TempDir(), t.TempDir(), t.TempDir()
	f.merges.fileRemotes, f.chatFetches.look = true, 20*time.Millisecond
	f.cfg.ChatFetch.URL, f.cfg.ChatFetch.Floor = filepath.Join(from, "{repo}"), "1"
	for _, r := range repos {
		aRepoWith(t, filepath.Join(from, r), "# "+r+"\n")
	}
	return f, from
}

func chatText(t *testing.T, f *Fleet, repo string) string {
	t.Helper()
	var b bytes.Buffer
	if _, err := f.chatArchive(t.Context(), repo, &b); err != nil {
		return err.Error()
	}
	return b.String()
}

func (f *Fleet) aged(t *testing.T, repo, file string, d time.Duration) {
	t.Helper()
	at := time.Now().Add(-d)
	if err := os.Chtimes(filepath.Join(f.fetchedDir(), repo+".git", file), at, at); err != nil {
		t.Fatal(err)
	}
}

func TestARepoIsFetchedOnce(t *testing.T) {
	f, from := newFetches(t, "api", "web")
	if err := f.chatFetch(t.Context(), "api"); err != nil {
		t.Fatal(err)
	}
	if got := chatText(t, f, "api"); !strings.Contains(got, "# api") {
		t.Errorf("%.200q", got)
	}
	if ents, _ := os.ReadDir(f.cfg.Code); len(ents) != 0 {
		t.Errorf("the code folder has %v", ents)
	}
	if got := f.chatAbout(t.Context(), []string{"api"}); got["api"] != "api" {
		t.Errorf("about: %q", got)
	}
	// Fresh, it is left as it is; old, it is fetched again; and when that fails the old one will do.
	aRepoCommit(t, filepath.Join(from, "api"), "# newer\n")
	if err := f.chatFetch(t.Context(), "api"); err != nil || !strings.Contains(chatText(t, f, "api"), "# api") {
		t.Errorf("%v, or it was fetched again", err)
	}
	f.aged(t, "api", fetchedAt, time.Hour)
	if err := f.chatFetch(t.Context(), "api"); err != nil || !strings.Contains(chatText(t, f, "api"), "# newer") {
		t.Errorf("%v, or the old one is still there", err)
	}
	source, _ := exec.Command("git", "-C", filepath.Join(from, "api"), "rev-parse", "HEAD").Output()
	if at, err := f.chatArchive(t.Context(), "api", io.Discard); err != nil || at.SHA != strings.TrimSpace(string(source)) || at.Branch != "" || time.Since(at.Fetched) > time.Minute {
		t.Errorf("after the refresh: %+v %v, want commit %s fetched now", at, err, source)
	}
	f.aged(t, "api", fetchedAt, time.Hour)
	os.RemoveAll(filepath.Join(from, "api"))
	if err := f.chatFetch(t.Context(), "api"); err != nil || !strings.Contains(chatText(t, f, "api"), "# newer") {
		t.Errorf("%v, or the old one is gone", err)
	}
	// One that is in the code folder is never fetched, whatever it is there.
	os.Symlink(filepath.Join(from, "web"), filepath.Join(f.cfg.Code, "web"))
	if err := f.chatFetch(t.Context(), "web"); err != nil || f.fetched("web") != "" {
		t.Errorf("%v, fetched to %q", err, f.fetched("web"))
	}
	if got := chatText(t, f, "web"); strings.Contains(got, "# web") {
		t.Error("a link in the code folder was read")
	}
	for _, n := range []string{"..", "../api", "a/b", "", "-x", ".git"} {
		if err := f.chatFetch(t.Context(), n); err == nil && !f.inCode(n) {
			t.Errorf("%q was fetched", n)
		}
	}
}

func TestManyAskForOneFetch(t *testing.T) {
	f, _ := newFetches(t, "api")
	f.chatFetches.one.Lock()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := f.chatFetch(t.Context(), "api"); err != nil {
				t.Error(err)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	f.chatFetches.mu.Lock()
	if n := len(f.chatFetches.running); n != 1 {
		t.Errorf("%d fetches", n)
	}
	f.chatFetches.mu.Unlock()
	f.chatFetches.one.Unlock()
	wg.Wait()
}

func TestAFetchThatFails(t *testing.T) {
	f, from := newFetches(t)
	err := f.chatFetch(t.Context(), "api")
	if err == nil {
		t.Fatal("it was fetched from nowhere")
	}
	if ents, _ := os.ReadDir(f.fetchedDir()); len(ents) != 0 {
		t.Errorf("left: %v", ents)
	}
	aRepoWith(t, filepath.Join(from, "api"), "# api\n")
	if again := f.chatFetch(t.Context(), "api"); again == nil || again.Error() != err.Error() {
		t.Errorf("asked again at once: %v", again)
	}
	f.chatFetches.failed["api"].at = time.Now().Add(-fetchSorry)
	if err := f.chatFetch(t.Context(), "api"); err != nil {
		t.Error(err)
	}
	f.cfg.ChatFetch.URL = ""
	if err := f.chatFetch(t.Context(), "docs"); err == nil || !strings.Contains(err.Error(), "no chat_fetch") {
		t.Errorf("%v", err)
	}
	if err := f.chatFetch(t.Context(), "api"); err != nil { // it is here
		t.Error(err)
	}
}

func TestTheRoomForFetchedRepos(t *testing.T) {
	f, from := newFetches(t, "a", "b", "c")
	free := int64(1 << 40)
	var mu sync.Mutex
	f.chatFetches.free = func(string) int64 { mu.Lock(); defer mu.Unlock(); return free }
	setFree := func(n int64) { mu.Lock(); free = n; mu.Unlock() }
	get := func(n string) error { delete(f.chatFetches.failed, n); return f.chatFetch(t.Context(), n) }
	for i, n := range []string{"a", "b"} {
		if err := get(n); err != nil {
			t.Fatal(err)
		}
		f.aged(t, n, fetchedMark, time.Duration(i+1)*time.Hour) // b is unused longer
	}
	// A folder that somebody else put there is never counted or removed, whatever its name.
	theirs := filepath.Join(f.fetchedDir(), "theirs.git")
	os.MkdirAll(theirs, 0o755)
	os.WriteFile(filepath.Join(theirs, "x"), make([]byte, 1<<20), 0o644)
	os.Symlink(filepath.Join(from, "a"), filepath.Join(f.fetchedDir(), "link.git"))
	os.Mkdir(filepath.Join(f.fetchedDir(), ".new-theirs"), 0o755)
	one := diskOf(f.fetched("a"))
	f.cfg.ChatFetch.Limit = strconv.FormatInt(one*2+one/2, 10)
	if err := get("c"); err != nil {
		t.Fatal(err)
	}
	if f.fetched("a") == "" || f.fetched("b") != "" || f.fetched("c") == "" {
		t.Errorf("here are a %q, b %q, c %q", f.fetched("a"), f.fetched("b"), f.fetched("c"))
	}
	for _, p := range []string{"theirs.git/x", "link.git", ".new-theirs"} {
		if _, err := os.Lstat(filepath.Join(f.fetchedDir(), p)); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(from, "a", "README.md")); err != nil {
		t.Error("what a link led to is gone")
	}
	if err := get("theirs"); err == nil || !strings.Contains(err.Error(), "did not make it") {
		t.Errorf("somebody else's folder: %v", err)
	}
	// What is being read stays.
	_, done := f.useFetched("a")
	_, done2 := f.useFetched("c")
	if err := get("b"); !errors.Is(err, agentchat.ErrNoRoom) || f.fetched("a") == "" || f.fetched("c") == "" {
		t.Errorf("with both in use: %v", err)
	}
	done()
	done2()
	// Below the floor nothing is fetched, and what is here still opens.
	f.cfg.ChatFetch.Floor, f.cfg.ChatFetch.Limit = "1gb", ""
	setFree(1<<30 - 1)
	if err := get("b"); !errors.Is(err, agentchat.ErrNoRoom) || f.fetched("a") == "" {
		t.Errorf("below the floor: %v", err)
	}
	f.aged(t, "a", fetchedAt, time.Hour)
	if err := get("a"); err != nil {
		t.Error(err)
	}
	setFree(1 << 40)
	f.cfg.ChatFetch.Limit = strconv.FormatInt(one/4, 10)
	if err := get("b"); !errors.Is(err, agentchat.ErrTooBig) || f.fetched("b") != "" {
		t.Errorf("one beyond all the room: %v", err)
	}
}

func TestATokenIsNowhere(t *testing.T) {
	f, _ := newFetches(t)
	file := filepath.Join(t.TempDir(), "token")
	f.cfg.ChatFetch.URL, f.cfg.ChatFetch.TokenFile = "https://127.0.0.1:1/acme/{repo}.git", file
	const secret = "made-up-token-value"
	os.WriteFile(file, []byte(secret+"\n"), 0o644)
	if _, err := f.fetchToken(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("a file that others read: %v", err)
	}
	os.Chmod(file, 0o600)
	if got, err := f.fetchToken(); got != secret || err != nil {
		t.Errorf("%q %v", got, err)
	}
	link := file + ".link"
	os.Symlink(file, link)
	f.cfg.ChatFetch.TokenFile = link
	if _, err := f.fetchToken(); err == nil {
		t.Error("a link was read")
	}
	f.cfg.ChatFetch.TokenFile = file
	var mu sync.Mutex
	var said []string
	f.Log = func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, fmt.Sprintf(format, a...))
	}
	err := f.chatFetch(t.Context(), "api")
	if err == nil {
		t.Fatal("fetched")
	}
	mu.Lock()
	defer mu.Unlock()
	if all := err.Error() + strings.Join(said, "\n"); strings.Contains(all, secret) || len(said) == 0 {
		t.Errorf("%q", all)
	}
	if got := hide(errors.New("bad header Zm9v and foo"), "foo", "Zm9v"); got.Error() != "bad header [token] and [token]" {
		t.Error(got)
	}
	f.cfg.ChatFetch.TokenFile, f.cfg.ChatFetch.TokenEnv = "", "NO_SUCH_TOKEN_HERE"
	if _, err := f.fetchToken(); err == nil || !strings.Contains(err.Error(), "NO_SUCH_TOKEN_HERE") {
		t.Errorf("%v", err)
	}
}

// A lock that a killed git left does not keep a clone as it is for ever.
func TestALockThatGitLeftBehind(t *testing.T) {
	f, from := newFetches(t, "api")
	if err := f.chatFetch(t.Context(), "api"); err != nil {
		t.Fatal(err)
	}
	again := func() string {
		t.Helper()
		f.aged(t, "api", fetchedAt, 25*time.Hour)
		delete(f.chatFetches.failed, "api")
		if err := f.chatFetch(t.Context(), "api"); err != nil {
			t.Fatal(err)
		}
		return chatText(t, f, "api")
	}
	for i, l := range append(slices.Clone(gitLocks), "objects/made-up.lock") {
		text := fmt.Sprintf("# number %d", i)
		aRepoCommit(t, filepath.Join(from, "api"), text+"\n")
		if err := os.WriteFile(filepath.Join(f.fetched("api"), l), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// A young one may be a git's that still runs: it is let be.
		if l == "shallow.lock" || l == "refs/heads/main.lock" {
			if got := again(); strings.Contains(got, text) {
				t.Errorf("%s: a young lock was taken away", l)
			}
			if at := f.staleFrom("api"); time.Since(at) < 24*time.Hour || at.IsZero() {
				t.Errorf("%s: the clone is of %v", l, at)
			}
		}
		f.aged(t, "api", l, fetchTime+time.Minute)
		if got := again(); !strings.Contains(got, text) {
			t.Errorf("%s: still %.600q", l, got)
		}
		if at := f.staleFrom("api"); !at.IsZero() {
			t.Errorf("%s: fetched, and said to be of %v", l, at)
		}
	}
	// One that must be made anew is not while it is read, and not lost.
	os.WriteFile(filepath.Join(f.fetched("api"), "x.lock"), nil, 0o600)
	f.aged(t, "api", "x.lock", time.Hour)
	_, done := f.useFetched("api")
	if got := again(); !strings.Contains(got, "# number") {
		t.Errorf("%.200q", got)
	}
	done()
	if ents, _ := os.ReadDir(f.fetchedDir()); len(ents) != 1 {
		t.Errorf("left: %v", ents)
	}
	again()
	if _, err := os.Lstat(filepath.Join(f.fetched("api"), "x.lock")); err == nil {
		t.Error("the lock is still there")
	}
}
