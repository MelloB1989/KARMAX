package agentchat

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

// The repos of a profile's more_repos. None is laid out as a chat starts. The
// model asks for one by the tool open_repo, over the way of the commands
// (commands.go), and fleetd lays it out in the running chat's folder, as it
// does the others. Who may read what is asked before every turn and at every
// open_repo. A repo that a chat's owner may not read, or not any more, is one
// that does not exist: neither the words nor the time an answer takes differ.

const (
	maxOpenRepos  = 8         // open in a chat beside the profile's repos
	maxRepoBytes  = 200 << 20 // of one, after the filter
	maxRepoFiles  = 30000
	layTime       = time.Minute
	fileOverhead  = 4096    // of a disk, for each file
	DefaultFloor  = 5 << 30 // what stays free of a disk
	wholeMark     = "whole" // the last file of what is laid out: without it something is missing
	noSuchRepo    = "There is no repository of that name that this chat can open."
	restoreTrials = 30
)

// restoreEvery is between two tries to lay out one that is being fetched; less in tests.
var restoreEvery = 20 * time.Second

// Why a repo cannot be had now, for Manager.Fetch.
var (
	ErrFetching = errors.New("the repo is being fetched for the first time")
	ErrNoRoom   = errors.New("there is too little room to fetch it")
	ErrTooBig   = errors.New("it is too big")
)

// ErrFull is a container whose disk has less room than must stay free.
var ErrFull = errors.New("the agent's disk is too full")

// errUnwanted is a repo that was put away while it was on its way.
var errUnwanted = errors.New("it is not wanted any more")

// RepoHost is a Host that lays out repos in a chat that runs.
type RepoHost interface {
	PoolHost
	// Lay puts a repo's files, cwd/<repo>/… of a tar that ends with wholeMark,
	// into the folder that a turn was started in, all at once. It needs size
	// bytes, and leaves floor bytes of the disk free.
	Lay(ctx context.Context, chat, turn, repo string, size, floor int64, files io.Reader) error
	// Laid are the names in the chat's folder.
	Laid(ctx context.Context, chat string) ([]string, error)
	// Unlay takes a repo out of it.
	Unlay(ctx context.Context, chat, repo string) error
}

// readable is what a chat's turn may read of its profile's repos: what its
// owner may, and everybody who wrote one of the messages that it answers.
type readable struct {
	all   bool // of the profile's repos every one, and there is nobody to ask
	may   map[string]bool
	more  []string // the repos of more_repos, those too that they may not read
	known bool     // false: nobody could say, and that is a no
}

func (r readable) one(repo string) bool { return r.may[repo] }

// askers are those whose words c's turn answers: its owner, as c itself, and
// the others, each as an owner of this chat.
func (c Chat) askers() []Chat {
	out := []Chat{c}
	for _, w := range c.Others {
		if w.ID <= c.Answered || c.Turn != nil && w.ID > c.Turn.Upto || slices.ContainsFunc(out[1:], func(x Chat) bool {
			return x.Owner == w.Login && x.Device == w.Device && x.Shared == w.Shared && x.Admin == w.Admin
		}) {
			continue
		}
		out = append(out, Chat{ID: c.ID, Profile: c.Profile, Owner: w.Login, Device: w.Device, Shared: w.Shared, Admin: w.Admin})
	}
	return out
}

// mayRead is what all of a turn's askers may read; nil is all of the profile's repos.
func (m *Manager) mayRead(ctx context.Context, c Chat, repos []string) (map[string]bool, bool) {
	var all map[string]bool
	for _, x := range c.askers() {
		may, known := m.Reads(ctx, x, slices.Clone(repos))
		if !known {
			return map[string]bool{}, false
		}
		if may == nil {
			continue
		}
		if all == nil {
			all = maps.Clone(may)
			continue
		}
		for n := range all {
			all[n] = all[n] && may[n]
		}
	}
	return all, true
}

// reads asks what a chat's turn may read. It always asks about every repo of the profile.
func (m *Manager) reads(ctx context.Context, c Chat, p custom.Profile) readable {
	r := readable{known: true}
	if p.HasMore() {
		var here []string
		if m.Here != nil {
			here = m.Here()
		}
		r.more = p.More(here)
	}
	var may map[string]bool
	if m.Reads != nil {
		may, r.known = m.mayRead(ctx, c, append(slices.Clone(p.Repos), r.more...))
	}
	r.all = may == nil && r.known
	r.may = map[string]bool{}
	for _, n := range p.Repos {
		r.may[n] = r.all || may[n]
	}
	for _, n := range r.more {
		r.may[n] = may[n]
	}
	return r
}

// of are those of a list that may be read; the list itself when that is all.
func (r readable) of(list []string) []string {
	if !slices.ContainsFunc(list, func(n string) bool { return !r.may[n] }) {
		return list
	}
	return slices.DeleteFunc(slices.Clone(list), func(n string) bool { return !r.may[n] })
}

// lost are the repos that a chat has read or may have, and may not any more.
func (r readable) lost(c Chat) (out []string) {
	if r.all {
		return nil
	}
	if c.unknown() { // the profile may have had other repos then
		return []string{"what it read before that was written down"}
	}
	for _, n := range c.Had {
		if !r.may[n] {
			out = append(out, n)
		}
	}
	return out
}

// unknown says that what a chat has read is not written down: it is from before that was done.
func (c Chat) unknown() bool { return c.Had == nil && (c.Session != "" || c.Agent != "") }

func (m *Manager) held() string {
	if m.Hold == nil {
		return ""
	}
	return m.Hold()
}

// hold notes when a chat that has no answer yet begins or ends to be held, and
// says whether that is new.
func (c *Chat) hold(held bool, now time.Time) bool {
	held = held && c.Ended.IsZero() && c.Said > c.Answered && (c.Turn == nil || !c.Turn.Live)
	if held == !c.HeldAt.IsZero() {
		return false
	}
	if held {
		c.HeldAt = now.UTC()
		return true
	}
	c.Quiet, c.HeldAt = now.Add(-c.quiet(now)).UTC(), time.Time{}
	return true
}

// quiet is how long ago the last word in a chat was, without the time it was held.
func (c Chat) quiet(now time.Time) time.Duration {
	from := c.Last
	if c.Quiet.After(from) {
		from = c.Quiet
	}
	if !c.HeldAt.IsZero() && c.HeldAt.Before(now) {
		now = c.HeldAt
	}
	return max(0, now.Sub(from))
}

// change files a chat's new state, unless it has ended.
func (m *Manager) change(id string, f func(*Chat)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil || !c.Ended.IsZero() {
		return ErrEnded
	}
	x := *c
	f(&x)
	return m.save(x)
}

// had writes down which repos a chat is about to have, before it does.
func (m *Manager) had(id string, repos ...string) error {
	if c, ok := m.Get(id); ok && c.Had != nil && !slices.ContainsFunc(repos, func(n string) bool { return !slices.Contains(c.Had, n) }) {
		return nil
	}
	return m.change(id, func(x *Chat) {
		x.Had = append([]string{}, x.Had...)
		for _, n := range repos {
			if !slices.Contains(x.Had, n) {
				x.Had = append(x.Had, n)
			}
		}
	})
}

// forget takes away all that a chat has of repos its owner may not read any
// more: its folders on every agent, with the user's own, and Claude Code's
// session, for that has the text of what was read. What was said stays, and the
// chat goes on from it. Its files are laid out anew in the turn that follows.
// The chat's layer is held.
func (m *Manager) forget(ctx context.Context, c Chat, lost []string) (Chat, error) {
	m.Log("chat %s: who asks may not read %s now: its files and its session are dropped", c.ID, strings.Join(lost, ", "))
	var wg sync.WaitGroup
	errs := make([]error, len(c.Used))
	for i, a := range c.Used {
		h := m.Host(a)
		if h == nil {
			continue
		}
		wg.Go(func() {
			ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			errs[i] = h.End(ectx, c.ID)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err == nil {
			continue
		}
		if c.Used[i] == c.Turn.Agent {
			return c, err
		}
		// No turn starts on what is left there: Gen is in the sum of a chat's files.
		m.Log("chat %s: its files on %s are not gone yet: %v", c.ID, c.Used[i], err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	is := m.chats[c.ID]
	if is.Turn == nil || is.Turn.key() != c.Turn.key() {
		return c, errTurnOver
	}
	x, t := *is, *is.Turn
	t.Prev, t.Bring, x.Turn = "", false, &t
	x.Session, x.On, x.Had, x.Gen = "", "", []string{}, x.Gen+1
	m.dropSessions(c.ID, "")
	if err := m.save(x); err != nil {
		return c, err
	}
	return *m.chats[c.ID], nil
}

// ofGen is the sum of a chat's files that no folder from before a forget has.
func ofGen(sum string, gen int) string {
	if gen == 0 {
		return sum
	}
	s := sha256.Sum256([]byte(sum + " " + strconv.Itoa(gen)))
	return hex.EncodeToString(s[:])
}

// layer has the files of a chat's folder change one at a time. A turn that
// must lay out the folder anew does not wait for a repo that is on its way in.
type layer struct {
	sync.Mutex
	stops  int    // Manager.mu: turns that want it
	cancel func() // Manager.mu: ends what is on its way
}

func (m *Manager) layerOf(chat string) *layer {
	if m.layers == nil {
		m.layers = map[string]*layer{}
	}
	l := m.layers[chat]
	if l == nil {
		l = &layer{}
		m.layers[chat] = l
	}
	return l
}

// anew holds a chat's layer for a turn that lays out its folder.
func (m *Manager) anew(chat string) (done func()) {
	m.mu.Lock()
	l := m.layerOf(chat)
	l.stops++
	if l.cancel != nil {
		l.cancel()
	}
	m.mu.Unlock()
	l.Lock()
	return func() {
		m.mu.Lock()
		l.stops--
		m.mu.Unlock()
		l.Unlock()
	}
}

// laying holds it for one repo.
func (m *Manager) laying(ctx context.Context, chat string, d time.Duration) (context.Context, func(), error) {
	m.mu.Lock()
	l := m.layerOf(chat)
	m.mu.Unlock()
	l.Lock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if l.stops > 0 {
		l.Unlock()
		return nil, nil, errTurnOver
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	l.cancel = cancel
	return ctx, func() {
		cancel()
		m.mu.Lock()
		l.cancel = nil
		m.mu.Unlock()
		l.Unlock()
	}, nil
}

// lay lays out one repo in the folder that c's turn was started in. That its owner may read it was just asked.
// wanted is asked once nothing else can change the chat's folder, for the repo's fetch may have taken a while.
func (m *Manager) lay(ctx context.Context, h RepoHost, c Chat, p custom.Profile, repo string, wanted func() bool) (at Commit, err error) {
	if m.Fetch != nil && slices.Contains(p.Written(), repo) {
		if err := m.Fetch(ctx, repo); err != nil {
			return at, err
		}
	}
	ctx, done, err := m.laying(ctx, c.ID, layTime)
	if err != nil {
		return at, err
	}
	defer done()
	if !wanted() {
		return at, errUnwanted
	}
	if err := m.had(c.ID, repo); err != nil {
		return at, err
	}
	f, err := os.CreateTemp("", "fleet-lay-*.tar")
	if err != nil {
		return at, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	b := &bounds{bytes: maxRepoBytes, files: maxRepoFiles}
	if at, err = m.checkoutIn(ctx, repo, p.Exclude, f, b); err != nil {
		return at, err
	}
	if err := oneFile(f, wholeMark, repo); err != nil {
		return at, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return at, err
	}
	need := maxRepoBytes - b.bytes + int64(maxRepoFiles-b.files)*fileOverhead
	return at, h.Lay(ctx, c.ID, c.Turn.ID, repo, need, cmp.Or(m.Floor, DefaultFloor), f)
}

// openRepo answers the tool open_repo: no name is the list, one opens it, and a second is put away for it.
func (m *Manager) openRepo(ctx context.Context, ph PoolHost, c Chat, args []string) string {
	p := m.Config().Profiles[c.Profile]
	h, ok := ph.(RepoHost)
	if !ok {
		return "Refused: this agent opens no repositories."
	}
	if len(args) > 2 {
		return "Refused: give one name, and after it at most one that is put away for it."
	}
	r := m.reads(ctx, c, p)
	if !r.known {
		m.Log("chat %s: who may read which repo is not known now, so it opens none", c.ID)
	}
	is, _ := m.Get(c.ID)
	if len(args) == 0 {
		return m.listed(ctx, is, p, r)
	}
	repo := args[0]
	switch {
	case !r.one(repo):
		m.Log("chat %s: open_repo %.120q refused: known to the profile %v, the right was answered %v", c.ID, repo, slices.Contains(r.more, repo), r.known)
		return noSuchRepo
	case slices.Contains(p.Repos, repo):
		return fmt.Sprintf("It is open already: the folder %s has it, and its file %s says at which commit.", repo, commitFile)
	}
	open := slices.Contains(is.Open, repo)
	if open {
		if has, err := h.Laid(ctx, c.ID); err == nil && slices.Contains(has, repo) {
			return fmt.Sprintf("It is open already: the folder %s has it, and its file %s says at which commit.", repo, commitFile)
		}
	}
	away := ""
	if len(args) == 2 {
		if away = args[1]; away == repo || !slices.Contains(is.Open, away) || !r.one(away) {
			return "Refused: the second name is to be one that open_repo opened."
		}
	}
	if len(is.Open) >= maxOpenRepos && !open && away == "" {
		return fmt.Sprintf("Refused: %d repositories are open, the most there may be: %s. Give the name of one of them as the second, and it is put away for this one.",
			len(is.Open), strings.Join(r.of(is.Open), ", "))
	}
	at, err := m.lay(ctx, h, c, p, repo, func() bool { return true })
	if err != nil {
		m.Log("chat %s: repo %s is not laid out on %s: %v", c.ID, repo, c.Turn.Agent, err)
	}
	switch {
	case err == nil:
	case errors.Is(err, ErrTooBig):
		return fmt.Sprintf("Refused: %s is too big to open here: at most %d MB and %d files of text.", repo, maxRepoBytes>>20, maxRepoFiles)
	case errors.Is(err, ErrFetching):
		return "It is being fetched for the first time, which takes a moment: ask again in a minute."
	case errors.Is(err, ErrNoRoom):
		return "It cannot be opened now: it is not here yet, and there is too little free disk space to fetch it. The operator can make room."
	case errors.Is(err, ErrFull):
		return "It cannot be opened now: this agent has too little free disk space. The operator can make room."
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("It was not opened: laying it out took longer than the %d seconds it may take.", int(layTime.Seconds()))
	default:
		return "It was not opened. The operator can see why in the log."
	}
	if err := m.change(c.ID, func(x *Chat) {
		x.Open = slices.DeleteFunc(slices.Clone(x.Open), func(n string) bool { return n == away || n == repo })
		x.Open = append(x.Open, repo)
	}); err != nil {
		m.Log("chat %s: that repo %s is open is not written down: %v", c.ID, repo, err)
	}
	m.Log("chat %s: repo %s is open on %s", c.ID, repo, c.Turn.Agent)
	text := fmt.Sprintf("The folder %s now has the repository %s as it was at %s. Read, Grep and Glob work on it.", repo, repo, at.says())
	if away != "" {
		m.unlay(ctx, h, c, away)
		text += " " + away + " is put away."
	}
	return text
}

func (m *Manager) unlay(ctx context.Context, h RepoHost, c Chat, repo string) {
	ctx, done, err := m.laying(ctx, c.ID, 30*time.Second)
	if err == nil {
		defer done()
		err = h.Unlay(ctx, c.ID, repo)
	}
	if err != nil {
		m.Log("chat %s: repo %s is not put away on %s: %v", c.ID, repo, c.Turn.Agent, err)
	}
}

// listed is the list of what a chat's owner may open.
func (m *Manager) listed(ctx context.Context, c Chat, p custom.Profile, r readable) string {
	names := r.of(r.more)
	if len(names) == 0 {
		return "There are no repositories that this chat can open."
	}
	about := map[string]string{}
	if m.About != nil && !leftOut(p.Exclude, "README.md") { // its first line is of a file that they do not get
		about = m.About(ctx, names)
	}
	var b strings.Builder
	b.WriteString("The repositories that this chat can open:\n")
	for i, n := range names {
		line := n
		if slices.Contains(c.Open, n) {
			line += " (open)"
		}
		if a := cmp.Or(p.MoreRepos.About[n], about[n]); a != "" {
			line += ": " + a
		}
		if m.Stale != nil {
			if at := m.Stale(n); !at.IsZero() {
				line += " [as it was on " + at.UTC().Format(time.DateOnly) + ": fetching it anew has failed since]"
			}
		}
		if b.Len()+len(line) > maxOutput-100 {
			fmt.Fprintf(&b, "and %d more\n", len(names)-i)
			break
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// restore lays out again what a chat had open, behind the turn that has begun.
func (m *Manager) restore(ctx context.Context, c Chat, p custom.Profile) {
	h, ok := m.Host(c.Turn.Agent).(RepoHost)
	if !ok || len(c.Open) == 0 || !p.HasMore() {
		return
	}
	key := "open " + c.ID + " " + c.Turn.key()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.serving[key] {
		return
	}
	m.serving[key] = true
	m.calls.Add(1)
	go func() {
		defer m.calls.Done()
		defer func() {
			m.mu.Lock()
			delete(m.serving, key)
			m.mu.Unlock()
		}()
		for n := 0; n < restoreTrials && m.restored(ctx, h, c, p) > 0; n++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(restoreEvery):
			}
		}
	}()
}

// restored lays out what is missing, and says how many are still being fetched.
func (m *Manager) restored(ctx context.Context, h RepoHost, c Chat, p custom.Profile) (later int) {
	r := m.reads(ctx, c, p)
	for _, repo := range c.Open {
		is, ok := m.Get(c.ID)
		if !ok || !is.Ended.IsZero() || ctx.Err() != nil || is.Gen != c.Gen || !is.Asleep.IsZero() ||
			is.Turn == nil && is.Agent != c.Turn.Agent || is.Turn != nil && is.Turn.key() != c.Turn.key() {
			return 0 // another turn's to do
		}
		if !slices.Contains(is.Open, repo) {
			continue // put away
		}
		if !r.one(repo) {
			if r.known && len(c.askers()) == 1 { // else it is back when the owner is alone again
				_ = m.change(c.ID, func(x *Chat) {
					x.Open = slices.DeleteFunc(slices.Clone(x.Open), func(n string) bool { return n == repo })
				})
			}
			continue
		}
		has, err := h.Laid(ctx, c.ID)
		if err == nil && slices.Contains(has, repo) {
			continue
		}
		if err == nil {
			_, err = m.lay(ctx, h, c, p, repo, func() bool {
				is, ok := m.Get(c.ID)
				return ok && is.Gen == c.Gen && slices.Contains(is.Open, repo)
			})
		}
		switch {
		case errors.Is(err, ErrFetching):
			later++
		case err != nil && !errors.Is(err, errTurnOver) && !errors.Is(err, errUnwanted):
			m.Log("chat %s: repo %s, which was open, is not laid out again on %s: %v", c.ID, repo, c.Turn.Agent, err)
		}
	}
	return later
}

// layScript unpacks beside the folder that the chat reads, where its user
// cannot look, and moves a repo that is whole into its place in one step. The
// turn it is for must have been started in this very folder: one that was laid
// out anew meanwhile takes nothing that was on its way to the last.
const layScript = `set -eu; umask 022
d="$1/$2"; t="$3"; repo="$4"; need="$5"; floor="$6"
[ -e "$d/turns/ready" ] && [ -e "$d/turns/$t.started" ] || exit 43
free=$(df -B1024 --output=avail "$d" | tail -n 1)
if [ "$free" -lt "$(((need + floor) / 1024))" ]; then cat > /dev/null; echo full; exit 0; fi
rm -rf "$d"/lay.*
new=$(mktemp -d "$d/lay.XXXXXXXX")
trap 'rm -rf "$new"' EXIT
tar -xi --no-same-owner --no-same-permissions -C "$new"
[ -f "$new/` + wholeMark + `" ] || { echo "the repo came in part" >&2; exit 1; }
mkdir -p "$new/cwd/$repo"
find "$new/cwd" ! -type f ! -type d -delete
chmod -R go+rX,go-w "$new/cwd"
[ -e "$d/turns/$t.started" ] || exit 43
[ ! -e "$d/cwd/$repo" ] || mv -T "$d/cwd/$repo" "$new/old"
mv -T "$new/cwd/$repo" "$d/cwd/$repo"
`

const laidScript = `d="$1/$2"
[ -e "$d/turns/ready" ] || exit 43
ls -A "$d/cwd"
`

const unlayScript = `set -eu; d="$1/$2"
[ -e "$d/cwd/$3" ] || exit 0
old=$(mktemp -d "$d/lay.XXXXXXXX")
mv -T "$d/cwd/$3" "$old/old"
rm -rf "$old"
`

func (h Container) Lay(ctx context.Context, chat, turn, repo string, size, floor int64, files io.Reader) error {
	if !custom.PlainRepo(repo) {
		return fmt.Errorf("repo %q refused", repo)
	}
	out, err := h.ready(h.sh(ctx, files, layScript, chat, turn, repo, strconv.FormatInt(size, 10), strconv.FormatInt(floor, 10)))
	if ctx.Err() != nil { // what a killed docker says is no reason
		return ctx.Err()
	}
	if err == nil && trimmed(out) == "full" {
		return ErrFull
	}
	return err
}

func (h Container) Laid(ctx context.Context, chat string) ([]string, error) {
	out, err := h.ready(h.sh(ctx, nil, laidScript, chat))
	return strings.Fields(string(out)), err
}

func (h Container) Unlay(ctx context.Context, chat, repo string) error {
	if !custom.PlainRepo(repo) {
		return fmt.Errorf("repo %q refused", repo)
	}
	_, err := h.sh(ctx, nil, unlayScript, chat, repo)
	return err
}
