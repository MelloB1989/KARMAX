package agentchat

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

// repoHost is a poolHost whose folders have repos: chat → repo → its text.
type repoHost struct {
	*poolHost
	rmu   sync.Mutex
	has   map[string]map[string]string
	block chan struct{} // a Lay waits for it, when there is one
	lays  int
}

func inTar(r io.Reader) map[string]string {
	out := map[string]string{}
	b, _ := io.ReadAll(r)
	for in := bytes.NewReader(b); in.Len() > 0; {
		for t := tar.NewReader(in); ; {
			h, err := t.Next()
			if err != nil {
				break
			}
			x, _ := io.ReadAll(t)
			out[h.Name] = string(x)
		}
	}
	return out
}

func reposIn(files map[string]string) map[string]string {
	out := map[string]string{}
	for n, text := range files {
		if rest, ok := strings.CutPrefix(n, "cwd/"); ok && path.Base(n) != commitFile {
			repo, _, _ := strings.Cut(rest, "/")
			out[repo] += text
		}
	}
	return out
}

func (h *repoHost) Prepare(ctx context.Context, chat string, uid int, r io.Reader) error {
	b, _ := io.ReadAll(r)
	if err := h.poolHost.Prepare(ctx, chat, uid, bytes.NewReader(append(b, "the-code"...))); err != nil {
		return err
	}
	h.rmu.Lock()
	defer h.rmu.Unlock()
	h.has[chat] = reposIn(inTar(bytes.NewReader(b)))
	return nil
}

func (h *repoHost) End(ctx context.Context, chat string) error {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	if !h.lost {
		delete(h.has, chat)
	}
	if h.lost {
		return errors.New("no route")
	}
	return h.poolHost.End(ctx, chat)
}

func (h *repoHost) Lay(ctx context.Context, chat, _, repo string, _, _ int64, r io.Reader) error {
	if h.block != nil {
		select {
		case <-h.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	files := inTar(r)
	h.rmu.Lock()
	defer h.rmu.Unlock()
	if files[wholeMark] != repo || h.has[chat] == nil {
		return ErrUnready
	}
	h.has[chat][repo] = reposIn(files)[repo]
	h.lays++
	return nil
}

func (h *repoHost) Laid(_ context.Context, chat string) (out []string, _ error) {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	for n := range h.has[chat] {
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

func (h *repoHost) Unlay(_ context.Context, chat, repo string) error {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	delete(h.has[chat], repo)
	return nil
}

type repoRig struct {
	*rig
	hs     map[string]*repoHost
	order  *[]string
	mu     sync.Mutex
	rights map[string][]string // login → the repos they may read
	away   bool                // nobody can say who may read what
	asked  [][]string
}

func (r *repoRig) let(login string, repos ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rights[login] = repos
}

// newRepos is a pool whose profile has web at the start, and api, infra, docs
// and twelve more to open.
func newRepos(t *testing.T) *repoRig {
	base, hs, order := newPool(t)
	r := &repoRig{rig: base, hs: map[string]*repoHost{}, order: order, rights: map[string][]string{}}
	for n, h := range hs {
		r.hs[n] = &repoHost{poolHost: h, has: map[string]map[string]string{}}
	}
	r.arm()
	return r
}

func (r *repoRig) arm() {
	r.Host = func(n string) Host {
		if h, ok := r.hs[n]; ok {
			return h
		}
		return nil
	}
	p := r.conf.Profiles["help"]
	p.MoreRepos = custom.MoreRepos{Names: []string{"*"}, Except: []string{"hidden*"}, About: map[string]string{"api": "The interface"}}
	r.conf.Profiles["help"] = p
	r.Here = func() []string {
		return []string{"web", "api", "infra", "docs", "Hidden-one", "r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8", "r9"}
	}
	r.Reads = func(_ context.Context, c Chat, repos []string) (map[string]bool, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.asked = append(r.asked, slices.Clone(repos))
		may := map[string]bool{}
		for _, n := range repos {
			may[n] = !r.away && slices.Contains(r.rights[c.Owner], n)
		}
		return may, !r.away
	}
	r.Archive = func(_ context.Context, repo string, w io.Writer) (Commit, error) {
		return Commit{SHA: testSHA, Branch: "main", At: time.Unix(1700000000, 0)}, oneFile(w, "x", "text of "+repo)
	}
}

// ask is the model's open_repo in the turn that runs.
func (r *repoRig) ask(id string, args ...string) string {
	r.t.Helper()
	c, _ := r.Get(id)
	if c.Turn == nil {
		r.t.Fatal("no turn")
	}
	return r.call(r.t.Context(), r.hs[c.Turn.Agent], c, Call{ID: "1", Name: custom.OpenRepo, Args: args})
}

func (r *repoRig) has(agent, id string, want ...string) {
	r.t.Helper()
	got, _ := r.hs[agent].Laid(r.t.Context(), id)
	if !slices.Equal(got, want) {
		r.t.Errorf("%s has %q of %s, want %q", agent, got, id, want)
	}
}

func (r *repoRig) say(id, agent, text string) Turn {
	r.t.Helper()
	t := r.hs[agent].answer(r.t, r.rig, id, text)
	r.step(1)
	return t
}

func TestAChatOpensARepo(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs")
	id := r.open("ada", "hi")
	r.step(1)
	r.has("a1", id, "web")
	if got := r.ask(id); got != "The repositories that this chat can open:\napi: The interface\ndocs\n" {
		t.Errorf("the list: %q", got)
	}
	if got := r.ask(id, "api"); !strings.HasPrefix(got, "The folder api now has the repository api as it was at its commit 0123456789ab of 2023-11-14") {
		t.Error(got)
	}
	r.has("a1", id, "api", "web")
	if got := r.hs["a1"].has[id]["api"]; got != "text of api" {
		t.Errorf("%q", got)
	}
	for _, again := range []string{"api", "web"} {
		if got := r.ask(id, again); !strings.HasPrefix(got, "It is open already") {
			t.Error(got)
		}
	}
	if got := r.ask(id); !strings.Contains(got, "api (open): The interface\n") {
		t.Errorf("the list: %q", got)
	}
}

// What one may not read, what is not there and what is no name are one and the same.
func TestAForbiddenRepoIsAnUnknownOne(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "hidden-one", "Hidden-one")
	id := r.open("ada", "hi")
	r.step(1)
	r.mu.Lock()
	r.asked = nil
	r.mu.Unlock()
	names := []string{"infra", "nothing-like-it", "Hidden-one", "hidden-one", "API", "Web", "..", ".", "", "../infra", "api/../infra", "./api", "api/", "/api",
		"api\x00", "api\n", " api", "-api", "--help", "*", "api;id", "$(id)", "%2e%2e/infra", "ａｐｉ", ".git", "api/.git", strings.Repeat("a", 5000)}
	for _, n := range names {
		if got := r.ask(id, n); got != noSuchRepo {
			t.Errorf("%.40q: %q", n, got)
		}
	}
	r.has("a1", id, "web")
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.asked) != len(names) {
		t.Errorf("asked %d times for %d names: how long an answer takes says which are known", len(r.asked), len(names))
	}
	for _, q := range r.asked {
		if !slices.Equal(q, r.asked[0]) {
			t.Errorf("asked about %q, and about %q", q, r.asked[0])
		}
	}
}

func TestTwoPeopleOnOneAgent(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	*r.order = []string{"a1"}
	p := r.conf.Profiles["help"]
	p.Slots, p.Repos = 3, []string{"web", "shop"}
	r.conf.Profiles["help"] = p
	r.let("ada", "web", "api")
	r.let("bob", "shop", "infra")
	a, b := r.open("ada", "hi"), r.open("bob", "ho")
	r.step(2)
	r.ask(a, "api")
	r.ask(b, "infra")
	r.has("a1", a, "api", "web")
	r.has("a1", b, "infra", "shop")
	for id, not := range map[string][]string{a: {"infra", "shop"}, b: {"api", "web"}} {
		list := r.ask(id)
		for _, n := range not {
			if strings.Contains(list, n) {
				t.Errorf("the list has %s: %q", n, list)
			}
			if got := r.ask(id, n); got != noSuchRepo {
				t.Errorf("%s: %q", n, got)
			}
		}
	}
}

// The brief names no repo that is not laid out for its reader.
func TestTheBriefTellsOfNoOtherRepo(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	p := r.conf.Profiles["help"]
	p.Repos = []string{"web", "shop"}
	r.conf.Profiles["help"] = p
	r.let("ada", "web", "api")
	var got string
	h := &keepsFiles{repoHost: r.hs["a1"], files: &got}
	r.Host = func(string) Host { return h }
	r.open("ada", "hi")
	r.step(1)
	if !strings.Contains(got, "The folder web has") || !strings.Contains(got, "open_repo") {
		t.Fatalf("no brief: %.300q", got)
	}
	for _, n := range []string{"shop", "infra", "Hidden", "docs"} {
		if strings.Contains(got, n) {
			t.Errorf("it names %s", n)
		}
	}
}

type keepsFiles struct {
	*repoHost
	files *string
}

func (h *keepsFiles) Prepare(ctx context.Context, chat string, uid int, r io.Reader) error {
	b, _ := io.ReadAll(r)
	*h.files = string(b)
	return h.repoHost.Prepare(ctx, chat, uid, bytes.NewReader(b))
}

func TestARightLostBetweenTurns(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.ask(id, "docs")
	r.say(id, "a1", "api says 42")
	if len(kept(t, r.rig)) != 1 {
		t.Fatal("no session is kept")
	}
	r.let("ada", "web", "docs")
	r.send(id, "and now?")
	r.step(1)
	until(t, "docs is back", func() bool {
		got, _ := r.hs["a1"].Laid(t.Context(), id)
		return slices.Equal(got, []string{"docs", "web"})
	})
	if n := kept(t, r.rig); len(n) != 0 {
		t.Errorf("the session that read it is still there: %q", n)
	}
	turn := r.say(id, "a1", "gone")
	if turn.Prev != "" || !strings.Contains(turn.Prompt, "What was said so far") || !strings.Contains(turn.Prompt, "api says 42") {
		t.Errorf("it goes on from session %q with %q", turn.Prev, turn.Prompt)
	}
	r.want(id, "idle", "hi", "api says 42", "and now?", "gone")
	r.send(id, "again")
	r.step(1)
	if got := r.ask(id, "api"); got != noSuchRepo {
		t.Error(got)
	}
	if turn := r.say(id, "a1", "ok"); turn.Prev == "" {
		t.Error("the new session is not gone on from")
	}
}

// A repo that was put away is still in the session.
func TestARightLostToWhatWasPutAway(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.ask(id, "docs", "api")
	r.has("a1", id, "docs", "web")
	r.say(id, "a1", "one")
	r.let("ada", "web", "docs")
	r.send(id, "two")
	r.step(1)
	if turn := r.say(id, "a1", "three"); turn.Prev != "" {
		t.Error("it goes on from the session that read api")
	}
}

// The right to one that every chat starts with goes the same way, also for a chat from before rights were asked.
func TestARightLostToAStartRepo(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	p := r.conf.Profiles["help"]
	p.Repos = []string{"web", "shop"}
	r.conf.Profiles["help"] = p
	reads := r.Reads
	r.Reads = nil
	id := r.open("ada", "hi")
	r.step(1)
	r.has("a1", id, "shop", "web")
	r.say(id, "a1", "one")
	r.Reads = reads
	r.let("ada", "web")
	r.send(id, "two")
	r.step(1)
	r.has("a1", id, "web")
	if turn := r.say(id, "a1", "three"); turn.Prev != "" {
		t.Error("it goes on from the session that read shop")
	}
}

// A turn that runs is let be; what comes after it is not.
func TestARightLostInATurn(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.let("ada", "web")
	if got := r.ask(id, "docs"); got != noSuchRepo {
		t.Error(got)
	}
	r.step(1)
	r.has("a1", id, "api", "web")
	r.say(id, "a1", "one")
	r.send(id, "two")
	r.step(1)
	r.has("a1", id, "web")
	if turn := r.say(id, "a1", "three"); turn.Prev != "" {
		t.Error("it goes on from the session that read api")
	}
}

// While its files are not known to be gone from the agent, no turn runs there.
func TestARightLostAndTheAgentAway(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.say(id, "a1", "one")
	r.let("ada", "web")
	r.hs["a1"].lost = true
	r.send(id, "two")
	r.step(2)
	if got := r.hs["a1"].starts; len(got) != 1 {
		t.Errorf("starts %v", got)
	}
	r.hs["a1"].lost = false
	r.step(1)
	r.has("a1", id, "web")
}

// An agent that a chat left keeps nothing that a later turn there could read.
func TestARightLostAndAnOldAgentAway(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.say(id, "a1", "one")
	r.held["a1"], r.hs["a1"].lost = true, true
	r.let("ada", "web")
	r.send(id, "two")
	r.step(1)
	r.on(id, "a2")
	r.has("a2", id, "web")
	r.say(id, "a2", "three")
	r.held["a1"], r.hs["a1"].lost, r.held["a2"], r.held["a3"] = false, false, true, true
	r.has("a1", id, "api", "web") // still
	r.send(id, "four")
	r.step(1)
	r.on(id, "a1")
	r.has("a1", id, "web")
}

func TestNobodyCanSayIsANo(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.say(id, "a1", "one")
	r.away = true
	r.send(id, "two")
	r.step(1)
	r.has("a1", id)
	if got := r.ask(id, "api"); got != noSuchRepo {
		t.Error(got)
	}
	if got := r.ask(id); got != "There are no repositories that this chat can open." {
		t.Error(got)
	}
	r.say(id, "a1", "three")
	r.away = false
	r.send(id, "four")
	r.step(1)
	until(t, "both are back", func() bool {
		got, _ := r.hs["a1"].Laid(t.Context(), id)
		return slices.Equal(got, []string{"api", "web"})
	})
}

func TestTheLimitsOfOpenRepos(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	p := r.conf.Profiles["help"]
	p.MoreRepos.Names = []string{"*", "far"} // which is to be fetched
	r.conf.Profiles["help"] = p
	r.let("ada", append(r.Here(), "far")...)
	id := r.open("ada", "hi")
	r.step(1)
	for _, n := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		r.ask(id, n)
	}
	got := r.ask(id, "r9")
	if !strings.HasPrefix(got, "Refused: 8 repositories are open") || !strings.Contains(got, "r1, r2") {
		t.Error(got)
	}
	if got := r.ask(id, "r9", "web"); !strings.HasPrefix(got, "Refused: the second name") {
		t.Error(got)
	}
	if got := r.ask(id, "r9", "r1"); !strings.HasSuffix(got, "r1 is put away.") {
		t.Error(got)
	}
	r.has("a1", id, "r2", "r3", "r4", "r5", "r6", "r7", "r8", "r9", "web")
	if got := r.ask(id, "a", "b", "c"); !strings.HasPrefix(got, "Refused:") {
		t.Error(got)
	}
	archive := r.Archive
	r.Archive = func(_ context.Context, _ string, w io.Writer) (Commit, error) {
		t := tar.NewWriter(w)
		for i := range maxRepoFiles + 1 {
			t.WriteHeader(&tar.Header{Name: strconv.Itoa(i), Mode: 0o644})
		}
		return Commit{At: time.Now()}, t.Close()
	}
	if got := r.ask(id, "api", "r2"); !strings.HasPrefix(got, "Refused: api is too big") {
		t.Error(got)
	}
	r.Archive = archive
	if _, err := r.checkoutIn(t.Context(), "api", nil, io.Discard, &bounds{bytes: 5, files: 9}); !errors.Is(err, ErrTooBig) {
		t.Errorf("over its bytes: %v", err)
	}
	for _, x := range []struct {
		err  error
		want string
	}{{ErrFetching, "It is being fetched"}, {ErrNoRoom, "It cannot be opened now: it is not here yet"}, {errors.New("https://user:pw@example.com"), "It was not opened. The operator"}} {
		r.Fetch = func(context.Context, string) error { return x.err }
		if got := r.ask(id, "far", "r2"); !strings.HasPrefix(got, x.want) {
			t.Error(got)
		}
	}
	r.has("a1", id, "r2", "r3", "r4", "r5", "r6", "r7", "r8", "r9", "web")
}

// box is the scripts of repos.go in a folder of their own.
func layBox(t *testing.T) (h Container, cwd string) {
	h, _ = newBox(t, `cat > /dev/null; echo '{"result":"ok"}'`)
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context(), Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Session: "s1", Tools: custom.DefaultTools, Prompt: "hi", Files: "sum"}); err != nil {
		t.Fatal(err)
	}
	return h, filepath.Join(h.Base, "agent-1", "cwd")
}

func names(t *testing.T, dir string) (out []string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestTheScriptsOfARepo(t *testing.T) {
	t.Parallel()
	h, cwd := layBox(t)
	ctx, d := t.Context(), filepath.Dir(cwd)
	files := func(mark bool, repo string, more ...tar.Header) *bytes.Buffer {
		b := &bytes.Buffer{}
		oneFile(b, "cwd/"+repo+"/x", "text")
		w := tar.NewWriter(b)
		for _, m := range more {
			w.WriteHeader(&m)
		}
		w.Close()
		if mark {
			oneFile(b, wholeMark, repo)
		}
		return b
	}
	if err := h.Lay(ctx, "agent-1", "5-1", "api", 10, 1, files(true, "api",
		tar.Header{Name: "cwd/api/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		tar.Header{Name: "cwd/api/pipe", Typeflag: tar.TypeFifo, Mode: 0o666})); err != nil {
		t.Fatal(err)
	}
	if got := names(t, filepath.Join(cwd, "api")); !slices.Equal(got, []string{"x"}) {
		t.Errorf("laid out: %q", got)
	}
	if got, err := h.Laid(ctx, "agent-1"); err != nil || !slices.Equal(got, []string{"api", "web"}) {
		t.Errorf("%q %v", got, err)
	}
	// In part, for another turn, beyond the disk or under another name: nothing of it is seen.
	if err := h.Lay(ctx, "agent-1", "5-1", "docs", 10, 1, files(false, "docs")); err == nil || !strings.Contains(err.Error(), "in part") {
		t.Errorf("in part: %v", err)
	}
	if err := h.Lay(ctx, "agent-1", "5-2", "docs", 10, 1, files(true, "docs")); !errors.Is(err, ErrUnready) {
		t.Errorf("another turn's: %v", err)
	}
	if err := h.Lay(ctx, "agent-1", "5-1", "docs", 10, 1<<60, files(true, "docs")); !errors.Is(err, ErrFull) {
		t.Errorf("no room: %v", err)
	}
	for _, n := range []string{"..", "../x", "a/b", "-rf", ".git", ""} {
		if h.Lay(ctx, "agent-1", "5-1", n, 10, 1, files(true, "x")) == nil || h.Unlay(ctx, "agent-1", n) == nil {
			t.Errorf("%q was taken for a name", n)
		}
	}
	// Again: the old files go.
	if err := h.Lay(ctx, "agent-1", "5-1", "api", 10, 1, files(true, "api", tar.Header{Name: "cwd/api/y", Typeflag: tar.TypeReg, Mode: 0o666})); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(cwd, "api", "y")); err != nil || fi.Mode().Perm()&0o022 != 0 {
		t.Errorf("%v %v", fi, err)
	}
	if err := h.Unlay(ctx, "agent-1", "api"); err != nil {
		t.Fatal(err)
	}
	if got := names(t, cwd); !slices.Equal(got, []string{"web"}) {
		t.Errorf("left: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(d, "lay.*")); len(left) > 0 {
		t.Errorf("left: %q", left)
	}
}

// A chat that wakes answers before what it had open is back.
func TestAWakeDoesNotWaitForItsRepos(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs", "infra")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.ask(id, "docs")
	r.say(id, "a1", "one")
	r.held["a1"] = true // the next answer comes from another agent, which has nothing of it
	h := r.hs["a2"]
	h.block = make(chan struct{})
	r.send(id, "two")
	r.step(1)
	r.on(id, "a2")
	r.has("a2", id, "web") // and the turn runs
	if len(h.starts) != 1 {
		t.Fatalf("starts %v", h.starts)
	}
	r.let("ada", "web", "docs", "infra") // api goes while it is on its way
	close(h.block)
	until(t, "docs is back", func() bool { got, _ := h.Laid(t.Context(), id); return slices.Contains(got, "docs") })
	if got := r.ask(id, "infra"); !strings.HasPrefix(got, "The folder infra") {
		t.Error(got)
	}
	r.say(id, "a2", "three")
	r.send(id, "four")
	r.step(1)
	until(t, "without api", func() bool {
		got, _ := h.Laid(t.Context(), id)
		return slices.Equal(got, []string{"docs", "infra", "web"})
	})
}

// What was open is laid out once its fetch is through, and not before.
func TestAWakeWaitsForAFetch(t *testing.T) {
	r := newRepos(t)
	defer func(d time.Duration) { restoreEvery = d }(restoreEvery)
	restoreEvery = 10 * time.Millisecond
	p := r.conf.Profiles["help"]
	p.MoreRepos.Names = []string{"*", "far"}
	r.conf.Profiles["help"] = p
	var mu sync.Mutex
	why, asked := error(nil), 0
	r.Fetch = func(_ context.Context, repo string) error {
		mu.Lock()
		defer mu.Unlock()
		if asked++; repo != "far" {
			t.Errorf("%s is to be fetched, and is not written out", repo)
		}
		return why
	}
	r.let("ada", "web", "far", "api")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	if got := r.ask(id, "far"); !strings.HasPrefix(got, "The folder far") {
		t.Fatal(got)
	}
	r.say(id, "a1", "one")
	r.held["a1"] = true
	mu.Lock()
	why, asked = ErrFetching, 0
	mu.Unlock()
	r.send(id, "two")
	r.step(1)
	until(t, "asked again", func() bool { mu.Lock(); defer mu.Unlock(); return asked > 2 })
	r.has("a2", id, "api", "web")
	mu.Lock()
	why = nil
	mu.Unlock()
	until(t, "far is back", func() bool { got, _ := r.hs["a2"].Laid(t.Context(), id); return slices.Contains(got, "far") })
}

// Who writes in somebody else's chat reads through it only what they may read themselves.
func TestAnotherWritersTurn(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs", "infra")
	r.let("bob", "web", "docs")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.ask(id, "docs")
	write := func(login, text string) {
		t.Helper()
		if _, err := r.Send(id, text, Writer{Login: login}, "", r.now, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	write("bob", "while a turn of ada's runs") // which is still hers
	if got := r.ask(id, "infra"); !strings.HasPrefix(got, "The folder infra") {
		t.Error(got)
	}
	r.say(id, "a1", "one")
	r.step(1)
	until(t, "bob's turn has docs", func() bool {
		got, _ := r.hs["a1"].Laid(t.Context(), id)
		return slices.Equal(got, []string{"docs", "web"})
	})
	for _, n := range []string{"infra", "api"} {
		if got := r.ask(id, n); got != noSuchRepo {
			t.Errorf("bob's turn, %s: %q", n, got)
		}
	}
	if list := r.ask(id); strings.Contains(list, "api") || strings.Contains(list, "infra") {
		t.Errorf("bob's turn lists %q", list)
	}
	if turn := r.say(id, "a1", "two"); turn.Prev != "" {
		t.Error("bob's turn goes on from the session that read api")
	}
	// Both at once: what both may read. And then ada's own again, with all she had open.
	write("ada", "mine")
	write("bob", "and mine")
	r.step(1)
	if got := r.ask(id, "api"); got != noSuchRepo {
		t.Error(got)
	}
	r.say(id, "a1", "three")
	write("ada", "alone")
	r.step(1)
	until(t, "ada's are back", func() bool {
		got, _ := r.hs["a1"].Laid(t.Context(), id)
		return slices.Equal(got, []string{"api", "docs", "infra", "web"})
	})
	if c, _ := r.Get(id); len(c.Others) != 0 {
		t.Errorf("still kept: %+v", c.Others)
	}
}

// A repo that moved from repos to more_repos was read all the same.
func TestARepoMovedToMoreRepos(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} { // the chat is from before it was written down
		r := newRepos(t)
		reads, p := r.Reads, r.conf.Profiles["help"]
		more := p.MoreRepos
		p.Repos, p.MoreRepos = []string{"web", "infra"}, custom.MoreRepos{}
		r.conf.Profiles["help"] = p
		r.Reads = func(context.Context, Chat, []string) (map[string]bool, bool) { return nil, true }
		id := r.open("ada", "hi")
		r.step(1)
		r.say(id, "a1", "infra says 42")
		if c, _ := r.Get(id); !slices.Equal(c.Had, []string{"web", "infra"}) {
			t.Errorf("had %q", c.Had)
		}
		if before {
			r.change(id, func(x *Chat) { x.Had = nil })
			r.send(id, "all is still everybody's")
			r.step(1)
			if turn := r.say(id, "a1", "yes"); turn.Prev == "" {
				t.Error("a session was dropped with nobody to ask")
			}
			if c, _ := r.Get(id); c.Had != nil {
				t.Errorf("it is not known what it read, and yet %q", c.Had)
			}
		}
		p.Repos, p.MoreRepos = []string{"web"}, more
		r.conf.Profiles["help"] = p
		r.Reads = reads
		r.let("ada", "web")
		r.send(id, "and now?")
		r.step(1)
		if turn := r.say(id, "a1", "x"); turn.Prev != "" {
			t.Errorf("before %v: it goes on from the session that read infra", before)
		}
		r.send(id, "again")
		r.step(1)
		if turn := r.say(id, "a1", "y"); turn.Prev == "" {
			t.Errorf("before %v: the new session is dropped too", before)
		}
	}
}

func TestHeldChatsKeepWhatTheyHave(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	r.say(id, "a1", "one")
	why := "nobody can be asked"
	r.Hold = func() string { return why }
	r.away = true
	r.send(id, "two")
	r.step(2)
	if status, _, got := r.Status(id); status != "paused" || got != why {
		t.Errorf("%s %q", status, got)
	}
	r.has("a1", id, "api", "web")
	why, r.away = "", false
	r.step(1)
	if turn := r.say(id, "a1", "three"); turn.Prev == "" {
		t.Error("its session is gone")
	}
}

// A turn that was given out before the hold waits for as long as it takes, and
// goes on with everything the chat had.
func TestATurnThatIsHeldLongIsNotFailed(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	first := r.say(id, "a1", "one")
	why := "nobody can be asked"
	var held atomic.Bool
	r.Hold = func() string {
		if held.Load() {
			return why
		}
		return ""
	}
	r.hs["a1"].mu.Lock()
	r.hs["a1"].lost = true // so that the turn is given out and does not start
	r.hs["a1"].mu.Unlock()
	r.send(id, "two")
	r.step(1)
	held.Store(true)
	r.away = true
	r.hs["a1"].mu.Lock()
	r.hs["a1"].lost = false
	r.hs["a1"].mu.Unlock()
	for range 5 {
		r.now = r.now.Add(lostAfter / 2)
		r.step(1)
	}
	if _, _, got := r.Status(id); got != why {
		t.Errorf("it says %q", got)
	}
	if c, _ := r.Get(id); c.Turn == nil || c.Tries != 1 || c.Turn.Live || c.Turn.Agent != "a1" {
		t.Errorf("%+v", c)
	}
	r.has("a1", id, "api", "web")
	held.Store(false)
	r.away = false
	r.step(2)
	if turn := r.say(id, "a1", "three"); turn.Prev != first.Session {
		t.Errorf("it goes on from %q, not %q", turn.Prev, first.Session)
	}
	r.has("a1", id, "api", "web")
}

// The time of a hold does not count towards the day after which a chat that
// nobody could answer ends; the time before and after it does.
func TestAHeldChatIsNotEnded(t *testing.T) {
	t.Parallel()
	for _, keep := range []string{"", "2d"} {
		r := newRepos(t)
		p := r.conf.Profiles["help"]
		if p.Keep = keep; keep == "" {
			p.Agents = []string{"a1"} // a profile whose chats end, and do not sleep
		}
		r.conf.Profiles["help"] = p
		r.let("ada", "web", "api")
		wait := func(d time.Duration) { r.now = r.now.Add(d); r.step(2) }
		why := ""
		hold := func() string { return why }
		r.Hold = hold
		id := r.open("ada", "hi")
		r.step(1)
		first := r.say(id, "a1", "one")

		nobody := func(Chat) bool { return false } // may be served, before and after the hold
		r.May = nobody
		r.send(id, "two")
		wait(20 * time.Hour)
		why = "nobody can be asked"
		r.step(1)
		wait(10 * 24 * time.Hour)
		before := r.Manager
		r.boot(r.DB, r.Dir) // fleetd starts anew meanwhile
		r.Host, r.Pool, r.Sessions, r.Reads, r.Hold, r.May = before.Host, before.Pool, before.Sessions, before.Reads, hold, nobody
		wait(10 * 24 * time.Hour)
		if c, _ := r.Get(id); !c.Ended.IsZero() || !c.Asleep.IsZero() || c.Session != first.Session {
			t.Fatalf("keep %q, held: %+v", keep, c)
		}
		why = ""
		r.step(1)
		wait(3 * time.Hour)
		if c, _ := r.Get(id); !c.Ended.IsZero() || !c.Asleep.IsZero() {
			t.Fatalf("keep %q, 23 hours without the hold: %+v", keep, c)
		}
		wait(2 * time.Hour)
		if c, _ := r.Get(id); c.Ended.IsZero() && c.Asleep.IsZero() {
			t.Errorf("keep %q, 25 hours without the hold: %+v", keep, c)
		}
	}
}

// A repo that is put away while it is on its way back does not come.
func TestPutAwayWhileItIsOnItsWay(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	p := r.conf.Profiles["help"]
	p.MoreRepos.Names = []string{"*", "api"}
	r.conf.Profiles["help"] = p
	r.let("ada", "web", "api", "docs")
	id := r.open("ada", "hi")
	r.step(1)
	r.ask(id, "api")
	c, _ := r.Get(id)
	h := r.hs[c.Turn.Agent]
	h.Unlay(t.Context(), id, "api") // as after a wake
	r.Fetch = func(context.Context, string) error {
		if got := r.ask(id, "docs", "api"); !strings.HasSuffix(got, "api is put away.") {
			t.Error(got)
		}
		return nil
	}
	r.restored(t.Context(), h, c, p)
	r.has("a1", id, "docs", "web")
}

func TestTheListSaysNothingOfAFileThatIsLeftOut(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs")
	r.About = func(context.Context, []string) map[string]string { return map[string]string{"docs": "of its README"} }
	id := r.open("ada", "hi")
	r.step(1)
	if got := r.ask(id); !strings.Contains(got, "docs: of its README") {
		t.Errorf("%q", got)
	}
	for _, x := range []string{"README.md", "*.md", "readme*"} {
		p := r.conf.Profiles["help"]
		p.Exclude = []string{x}
		r.conf.Profiles["help"] = p
		if got := r.ask(id); strings.Contains(got, "of its README") || !strings.Contains(got, "docs\n") || !strings.Contains(got, "api: The interface") {
			t.Errorf("exclude %s: %q", x, got)
		}
	}
}

func TestTheListSaysHowOldACloneIs(t *testing.T) {
	t.Parallel()
	r := newRepos(t)
	r.let("ada", "web", "api", "docs")
	r.Stale = func(repo string) (at time.Time) {
		if repo == "api" {
			at = time.Date(2026, 5, 4, 3, 0, 0, 0, time.UTC)
		}
		return at
	}
	id := r.open("ada", "hi")
	r.step(1)
	if got := r.ask(id); !strings.Contains(got, "api: The interface [as it was on 2026-05-04: fetching it anew has failed since]\ndocs\n") {
		t.Errorf("%q", got)
	}
}
