package devpods

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

const (
	linkUser = "10001:10001"
	// Each chat in a devpod is a user of its own, from firstUser on. No number is
	// given twice in one devpod, and the image has names for no more than these.
	firstUser = 10101
	lastUser  = 10299

	label   = "karmax.devpod"
	owner   = "devpods.owner"
	network = "devpods"
	bridge  = "devpods0" // as net.nft has it

	every     = 2 * time.Second
	syncEvery = 30 * time.Second
	wakeMost  = 10 * time.Minute // a machine that does not answer for so long is a failed start
	makeTries = 3
	// limitWait is how long an account that hit its limit gets no devpod's turn, as for other chats.
	limitWait = 5 * time.Minute
)

// adoptLoginMost is how long a devpod taken on after a restart has for its login, as relogin gives one.
var adoptLoginMost = time.Minute

//go:embed scripts/net.nft
var netRules string

// Config is what a fleet sets (config.Devpods), with its defaults filled in.
type Config struct {
	Exec       []string // the docker CLI prefix that reaches the machine
	Image      string
	Max        int // devpods at once, each a person's
	PerAccount int
	Accounts   []string // the only ones to use, all when empty
	CPU        float64  // at most; CPUShare while the others are busy
	CPUShare   float64
	Processes  int
	MemGB      float64
	DiskGB     int // 0 is no limit
	DNS        []string
}

// Manager has every devpod of a fleet.
type Manager struct {
	Config
	Docker interface {
		target.Runner
		target.Streamer
	}
	// Awake says the machine answers, and wakes it when it does not.
	Awake func(ctx context.Context) bool
	// Rooms are the fleet's accounts as they are now, and Login one's Claude login.
	Rooms func() []accounts.Account
	Login func(account string) string
	// Own is a person's own token, which their devpod gets before any account of the fleet; nil when people have none.
	Own func(login string) Own
	// Doubt is told of a turn that failed on a person's own token, for another reason than its limit.
	Doubt func(login string)
	// Use is how much of each account's nearest limit is used, in percent; nil when nobody knows.
	Use func() map[string]*float64
	// Live says a chat may be in a devpod: one with none that may is destroyed.
	Live func(chat string) bool
	// Changed says that a chat's devpod is in another state.
	Changed func()
	Broker  *access.Broker
	Log     func(format string, args ...any)

	mu       sync.Mutex
	pods     map[string]*pod      // by their owner's login, as key has it
	limited  map[string]time.Time // account → no turn before
	why      map[string]string    // chat → why its last devpod did not start
	find     bool                 // somebody waits to know which run
	adopted  bool                 // those that ran before fleetd started are known
	synced   time.Time
	hub      hub
	noQuota  atomic.Bool
	adopting sync.Mutex // one adopt at a time: the starts after a wake or a restart all ask at once
	wg       sync.WaitGroup
}

// pod is one person's devpod, with all their chats in it.
type pod struct {
	owner       string // as key has it
	account     string // "" waits for one
	state       string
	asked       time.Time // since when it waits, or was asked for
	since, last time.Time
	next        time.Time
	tries       int
	busy        bool // it is made, given another login or destroyed now
	stop        context.CancelFunc
	chats       map[string]*room
	user        int    // the last number given to a chat
	ending      bool   // its end was decided: it takes no chat and no turn any more, and its chats are lost when it is removed
	left        string // a chat that was in it and was cleared, for wipe
	anew        bool   // its container was started anew: it runs without its login, its values and its masks

	hasOwn bool // its person's own token was put into it
	renew  bool // that token is another one now
	noOwn  bool // that token could not be opened: one of the fleet's until it is replaced
}

// key is the one spelling of a login.
func key(login string) string { return strings.ToLower(strings.TrimSpace(login)) }

// name is a devpod's container: docker itself has no second one of a person's.
func name(owner string) string {
	sum := sha256.Sum256([]byte(owner))
	return "devpod-" + hex.EncodeToString(sum[:8])
}

// docker runs one command of docker on the machine.
func (m *Manager) docker(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	return m.Docker.Run(ctx, append(slices.Clone(m.Exec), args...), stdin)
}

// noPod says that an error of docker's is a container that is not there, not a machine that does not answer.
func noPod(err error) bool {
	return errors.Is(err, errNoRoom) || err != nil && (strings.Contains(err.Error(), "No such container") || strings.Contains(err.Error(), "is not running"))
}

// Run looks after the devpods until ctx ends. They live on: the next fleetd finds them.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		m.step(ctx, time.Now())
		select {
		case <-ctx.Done():
			m.wg.Wait()
			return
		case <-t.C:
		}
	}
}

func (m *Manager) init() {
	if m.pods == nil {
		m.pods, m.limited, m.why = map[string]*pod{}, map[string]time.Time{}, map[string]string{}
	}
}

// Need asks for a chat's place in its owner's devpod, and says whether it can
// take a turn now. People who wait get a devpod in the order they asked in.
func (m *Manager) Need(chat, owner string, now time.Time) (ready bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	p := m.pod(owner, now)
	r := p.chats[chat]
	if r == nil {
		p.chats[chat] = &room{chat: chat}
		return false
	}
	if p.state != devpods.Running || p.busy || p.ending || p.anew || p.account == "" { // without an account it waits for another's login
		return false
	}
	if m.limited[p.account].After(now) { // another account's login for the next turns: those that run end on the old one
		p.account, p.asked = "", now
		return false
	}
	if !r.ready || r.busy || r.over {
		return false
	}
	p.last = now
	return true
}

// Find has those that run looked for, on a machine that is woken for it.
func (m *Manager) Find() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.find = true
}

// ErrThere is a backup for a chat that is in a devpod.
var ErrThere = errors.New("this chat has a devpod: a backup is taken when it is gone")

// Restore asks for a chat's place made from a backup's file, in its owner's
// devpod or a new one. The file is the manager's when there is no error.
func (m *Manager) Restore(chat, owner, file string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	p := m.pod(owner, now)
	if r := p.chats[chat]; r != nil && (r.user != 0 || r.busy || r.backup != "") { // one that is on its way out too
		return ErrThere
	}
	p.chats[chat] = &room{chat: chat, backup: file}
	return nil
}

// State is a chat's devpod's: "" when the chat is in none, and known is false while
// that cannot be said, because the machine has not answered since fleetd started.
func (m *Manager) State(chat string) (state string, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, r := m.room(chat)
	switch {
	case r == nil:
		return "", m.adopted
	case p.state == "" && p.account == "" && r.backup == "":
		return "", true
	case p.state != devpods.Running || !r.ready:
		return devpods.Starting, true
	}
	return devpods.Running, true
}

// Place is the place of a chat's owner among those that wait for a devpod or an
// account, 0 when they do not; why is what kept the chat's last start from working.
func (m *Manager) Place(chat string) (place int, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	why = m.why[chat]
	if p, r := m.room(chat); p != nil && !r.over {
		if place = slices.Index(m.waiting(), p) + 1; place > 0 && p.state == "" && m.made() >= m.Max {
			why = cmp.Or(why, fmt.Sprintf("all %d devpods are taken: yours starts when one ends, and an admin can end one (fleetctl devpods end)", m.Max))
		}
		return place, why
	}
	return 0, why
}

// made is how many devpods there are or are being made. m.mu is held.
func (m *Manager) made() (n int) {
	for _, p := range m.pods {
		if p.account != "" || p.state == devpods.Running {
			n++
		}
	}
	return n
}

func (m *Manager) waiting() (out []*pod) {
	for _, p := range m.pods {
		if p.account == "" {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b *pod) int { return cmp.Or(a.asked.Compare(b.asked), cmp.Compare(a.owner, b.owner)) })
	return out
}

// step gives accounts to those that wait and begins what is due.
func (m *Manager) step(ctx context.Context, now time.Time) {
	var rooms []accounts.Account
	m.mu.Lock()
	m.init()
	waits, find := len(m.waiting()) > 0, m.find && !m.adopted
	sync := (len(m.pods) > 0 || !m.adopted) && now.Sub(m.synced) >= syncEvery
	if sync {
		m.synced = now
	}
	var chats []string
	for _, p := range m.pods {
		chats = slices.AppendSeq(chats, maps.Keys(p.chats))
	}
	m.mu.Unlock()
	dead := map[string]bool{}
	for _, chat := range chats { // asked without the lock: who answers has one of their own
		dead[chat] = !m.Live(chat)
	}
	if waits {
		rooms = accounts.Only(m.Rooms(), m.Accounts)
	}
	own := m.owns()
	if sync {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			if find && !m.Awake(ctx) {
				return
			}
			m.sync(ctx)
		}()
	}

	changed := false
	defer func() {
		if changed {
			m.Changed()
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range rooms {
		rooms[i].Limited = rooms[i].Limited || m.limited[rooms[i].Name].After(now)
	}
	open := map[string]int{}
	for _, p := range m.pods {
		if p.ending {
			if p.still() && !now.Before(p.next) {
				m.finish(ctx, p, now)
			}
			continue
		}
		over := true
		for chat, r := range p.chats {
			over = over && dead[chat] && !r.busy
		}
		if over && !p.busy {
			if p.state == "" { // nothing was made for it
				m.forget(p, false)
			} else if !now.Before(p.next) {
				m.finish(ctx, p, now)
			}
			continue // what is on its way out keeps nobody waiting
		}
		if p.anew {
			if p.still() && !now.Before(p.next) {
				m.Log("devpod of %s: its container was started anew: it is destroyed", p.owner)
				for chat := range p.chats {
					m.why[chat] = "its devpod's machine or container was started anew"
				}
				m.finish(ctx, p, now)
			}
			continue
		}
		m.rooms(ctx, p, dead, now)
		m.mind(ctx, p, own, now)
		if p.account != "" {
			open[p.account]++
		}
	}
	made := m.made()
	for _, p := range m.waiting() {
		if p.busy || p.ending || p.state == "" && made >= m.Max {
			continue
		}
		account := m.ownFor(p, own, now)
		if account == "" {
			account, _ = accounts.Pick(rooms, open, m.PerAccount)
		}
		if account == "" {
			continue // one behind it may have a token of its own
		}
		open[account]++ // a start counts at once
		if p.account = account; p.state == "" {
			made++
			p.state, changed = devpods.Starting, true
			continue
		}
		m.do(p, func() { m.relogin(ctx, p, account) })
	}
	for _, p := range m.pods {
		if p.state == devpods.Starting && !p.busy && !p.ending && !now.Before(p.next) {
			m.do(p, func() { m.start(ctx, p) })
		}
	}
}

// finish begins a devpod's end. m.mu is held.
func (m *Manager) finish(ctx context.Context, p *pod, now time.Time) {
	p.ending, p.next = true, now.Add(syncEvery) // the next try, when its machine does not answer
	m.do(p, func() { _ = m.destroy(ctx, p) })
}

// do runs one thing at a time for a devpod. m.mu is held.
func (m *Manager) do(p *pod, f func()) {
	p.busy = true
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		f()
		m.mu.Lock()
		p.busy = false
		m.mu.Unlock()
		m.Changed()
	}()
}

// forget drops a devpod that is not there. The chats that were not in it yet
// keep their place, for a new one, unless it was given up. m.mu is held.
func (m *Manager) forget(p *pod, keep bool) {
	if p.stop != nil {
		p.stop()
	}
	if m.pods[p.owner] != p {
		return
	}
	delete(m.pods, p.owner)
	next := &pod{owner: p.owner, asked: time.Now(), chats: map[string]*room{}}
	for chat, r := range p.chats {
		switch {
		case keep && r.user == 0 && !r.busy:
			next.chats[chat] = r
		case r.backup != "":
			os.Remove(r.backup)
		}
	}
	if len(next.chats) > 0 {
		m.pods[p.owner] = next
	}
}

// still says that nothing is done to a devpod or to a chat in it now. m.mu is held.
func (p *pod) still() bool { return !p.busy && p.rest() }

// rest says that nothing is done to a chat in a devpod now. m.mu is held.
func (p *pod) rest() bool {
	for _, r := range p.chats {
		if r.busy {
			return false
		}
	}
	return true
}

// start makes a devpod; one that does not start is tried again, then given up.
func (m *Manager) start(ctx context.Context, p *pod) {
	err := m.make(ctx, p)
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pods[p.owner] != p { // destroyed meanwhile
		return
	}
	if err == nil {
		p.state, p.tries = devpods.Running, 0
		p.since, p.last = time.Now(), time.Now()
		return
	}
	m.Log("devpod of %s on %s: it did not start: %v", p.owner, p.account, err)
	if errors.Is(err, errOwn) { // at once with another account
		p.noOwn, p.account, p.state = true, "", ""
		return
	}
	p.tries++
	p.next = time.Now().Add(time.Duration(p.tries) * 10 * time.Second)
	if p.tries >= makeTries {
		for chat := range p.chats {
			m.why[chat] = "its devpod did not start"
		}
		m.forget(p, false)
	}
}

func (m *Manager) make(ctx context.Context, p *pod) (err error) {
	ctx, cancel := context.WithTimeout(ctx, wakeMost+15*time.Minute)
	defer cancel()
	for began := time.Now(); !m.Awake(ctx); {
		if time.Since(began) > wakeMost {
			return errors.New("its machine does not answer")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	if err := m.adopt(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	ran := !p.since.IsZero()
	m.mu.Unlock()
	if ran { // it ran all along: fleetd was started anew
		return nil
	}
	defer func() {
		if err != nil {
			gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if rerr := m.remove(gctx, p.owner); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()
	if err := m.guard(ctx); err != nil {
		return fmt.Errorf("its network is not guarded, so it is not started: %w", err)
	}
	if err := m.remove(ctx, p.owner); err != nil { // what an earlier try left
		return err
	}
	_, err = m.docker(ctx, nil, m.runArgs(p)...)
	if err != nil && strings.Contains(err.Error(), "storage-opt") { // sync watches the size all the same
		m.noQuota.Store(true)
		m.Log("devpods: docker on their machine cannot limit a container's disk (it can with overlay2 on xfs with pquota): one over %d GB is destroyed when that is seen", m.DiskGB)
		_, err = m.docker(ctx, nil, m.runArgs(p)...)
	}
	if err != nil {
		return err
	}
	if err := m.login(ctx, p.owner, p.account); err != nil {
		return err
	}
	m.link(ctx, p)
	return m.mark(ctx, p.owner, p.account)
}

// mark says in a devpod which account it is on. It is the last step of making
// one: adopt takes on none without it, for it may lack its login.
// Only linkUser can write there.
func (m *Manager) mark(ctx context.Context, owner, account string) error {
	m.mu.Lock()
	if p := m.pods[owner]; p != nil && p.hasOwn && OwnerOf(account) == "" {
		account += ownMark
	}
	m.mu.Unlock()
	_, err := m.docker(ctx, nil, "exec", "-u", linkUser, name(owner), "sh", "-c",
		`printf %s "$1" > /run/devpod/account.part && mv /run/devpod/account.part /run/devpod/account`, "devpod", account)
	return err
}

// marked is the account of a devpod that is whole, "" for one that is not.
func (m *Manager) marked(ctx context.Context, owner string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, err := m.docker(ctx, nil, "exec", "-u", linkUser, name(owner), "sh", "-c", "cat /run/devpod/account 2>/dev/null || :")
	return strings.TrimSpace(string(b)), err
}

// runArgs are a devpod's limits. It has no volume, no port and no environment
// of fleetd's: all it is given comes in by its main process.
func (m *Manager) runArgs(p *pod) []string {
	n := func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
	mem := strconv.FormatInt(int64(m.MemGB*1024), 10) + "m"
	args := []string{"run", "-d", "--rm", "--init", "--name", name(p.owner), "--hostname", "devpod",
		"--label", label + "=1", "--label", owner + "=" + p.owner,
		"--user", linkUser, "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--ipc", "private", "--cgroupns", "private",
		"--cpus", n(m.CPU), "--cpu-shares", strconv.Itoa(int(m.CPUShare * 1024)), "--memory", mem, "--memory-swap", mem, "--pids-limit", strconv.Itoa(m.Processes), "--ulimit", "core=0",
		"--network", network, "--log-driver", "none",
		"--tmpfs", "/run/devpod:rw,nosuid,nodev,noexec,size=16m,mode=0711,uid=10001,gid=10001"}
	if m.DiskGB > 0 && !m.noQuota.Load() {
		args = append(args, "--storage-opt", "size="+strconv.Itoa(m.DiskGB)+"G")
	}
	for _, d := range m.DNS {
		args = append(args, "--dns", d)
	}
	return append(args, "--entrypoint", "devpod-link", m.Image, "serve")
}

// guard has the machine's network for devpods, with its rules in force.
func (m *Manager) guard(ctx context.Context) error {
	if _, err := m.docker(ctx, nil, "network", "inspect", network); err != nil {
		if _, err := m.docker(ctx, nil, "network", "create", "--driver", "bridge", "-o", "com.docker.network.bridge.name="+bridge,
			"-o", "com.docker.network.bridge.enable_icc=false", network); err != nil && !strings.Contains(err.Error(), "already exists") {
			return err
		}
	}
	b, err := m.docker(ctx, nil, "network", "inspect", "-f", `{{index .Options "com.docker.network.bridge.name"}} {{.EnableIPv6}}`, network)
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(b)); got != bridge+" false" {
		return fmt.Errorf("the network %s is another one than fleetd makes (%s): remove it", network, got)
	}
	_, err = m.docker(ctx, strings.NewReader(netRules), "run", "--rm", "-i", "--network", "host", "--user", "0", "--cap-drop", "ALL", "--cap-add", "NET_ADMIN",
		"--security-opt", "no-new-privileges", "--log-driver", "none", "--entrypoint", "/usr/sbin/nft", m.Image, "-f", "-")
	return err
}

// login puts an account's Claude login into a devpod.
func (m *Manager) login(ctx context.Context, owner, account string) error {
	l := m.Login(account)
	if l == "" && OwnerOf(account) != "" {
		return errOwn
	}
	if OwnerOf(account) != "" { // before it is there: what may have it counts
		m.mu.Lock()
		if p := m.pods[owner]; p != nil {
			p.hasOwn = true
		}
		m.mu.Unlock()
	}
	if l == "" {
		return fmt.Errorf("%s has no login of its own to give", account)
	}
	_, err := m.docker(ctx, strings.NewReader(l), "exec", "-i", "-u", linkUser, name(owner), "devpod-link", "login", "set")
	return err
}

func (m *Manager) relogin(ctx context.Context, p *pod, account string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if anew, _ := m.startedAnew(ctx, p); anew {
		return // a mark now would hide it
	}
	err := m.mark(ctx, p.owner, account) // first: adopt gives a devpod the login of the account it is marked with
	if err == nil {
		err = m.login(ctx, p.owner, account)
	}
	if err == nil {
		m.Log("devpod of %s: it goes on with the login of %s", p.owner, account)
		return
	}
	m.Log("devpod of %s: the login of %s: %v", p.owner, account, err)
	m.mu.Lock()
	defer m.mu.Unlock()
	p.account = ""
	p.noOwn = p.noOwn || errors.Is(err, errOwn)
	if noPod(err) && p.rest() {
		m.forget(p, true)
	}
}

// startedAnew says that a devpod's container was stopped and started again since
// it was made: its mark was in memory, and went with the login and all that
// devpod-link had. The next step destroys such a one.
func (m *Manager) startedAnew(ctx context.Context, p *pod) (bool, error) {
	account, err := m.marked(ctx, p.owner)
	if err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if account == "" && p.state == devpods.Running { // one that is being made has no mark yet
		p.anew = true
	}
	return p.anew, nil
}

// link keeps the broker's pipe to a devpod while there is one.
func (m *Manager) link(ctx context.Context, p *pod) {
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	m.mu.Lock()
	if p.stop != nil {
		p.stop()
	}
	p.stop = stop
	m.mu.Unlock()
	go func() {
		for first := true; ctx.Err() == nil; first = false {
			if !first { // the pipe broke: perhaps with the container
				anew, err := m.startedAnew(ctx, p)
				if anew {
					return
				}
				if err != nil {
					if ctx.Err() == nil {
						m.Log("devpod of %s: its link: %v", p.owner, err)
					}
					select {
					case <-ctx.Done():
					case <-time.After(2 * time.Second):
					}
					continue
				}
			}
			in, toPod := io.Pipe()
			fromPod, out := io.Pipe()
			lctx, cancel := context.WithCancel(ctx)
			go func() {
				_, err := m.Docker.Stream(lctx, append(slices.Clone(m.Exec), "exec", "-i", "-u", linkUser, name(p.owner), "devpod-link", "attach"), in, out)
				out.CloseWithError(cmp.Or(err, io.EOF))
				in.Close()
			}()
			err := m.Broker.Link(lctx, p.owner, toPod, fromPod)
			cancel()
			toPod.Close()
			fromPod.Close()
			if ctx.Err() == nil && err != nil {
				m.Log("devpod of %s: its link: %v", p.owner, err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

type listed struct {
	state string
	size  float64 // GB, when it was asked for
}

// list has the devpods that the machine has, by owner.
func (m *Manager) list(ctx context.Context, more ...string) (map[string]listed, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, err := m.docker(ctx, nil, append([]string{"ps", "-a", "--filter", "label=" + label, "--format", "{{json .}}"}, more...)...)
	if err != nil {
		return nil, err
	}
	out := map[string]listed{}
	for s := bufio.NewScanner(bytes.NewReader(b)); s.Scan(); {
		var r struct{ Labels, State, Size string }
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			return nil, err
		}
		for kv := range strings.SplitSeq(r.Labels, ",") {
			if k, v, _ := strings.Cut(kv, "="); k == owner && v != "" {
				out[v] = listed{state: r.State, size: gigabytes(r.Size)}
			}
		}
	}
	return out, nil
}

// gigabytes reads the first size of docker's "1.2GB (virtual 5GB)".
func gigabytes(s string) float64 {
	s, _, _ = strings.Cut(s, " ")
	for unit, by := range map[string]float64{"TB": 1e3, "GB": 1, "MB": 1e-3, "kB": 1e-6} {
		if n, ok := strings.CutSuffix(s, unit); ok {
			f, _ := strconv.ParseFloat(n, 64)
			return f * by
		}
	}
	return 0
}

// adopt takes on the devpods that ran before fleetd started, with the chats in
// them. One that is asked for meanwhile turns out to be one of them: nothing is
// made before this is done.
func (m *Manager) adopt(ctx context.Context) error {
	m.adopting.Lock()
	held := true
	defer func() {
		if held {
			m.adopting.Unlock()
		}
	}()
	m.mu.Lock()
	done := m.adopted
	m.mu.Unlock()
	if done {
		return nil
	}
	there, err := m.list(ctx)
	if err != nil {
		return err
	}
	type found struct {
		account string
		own     bool // it had its person's own token before
		chats   []*room
	}
	on := map[string]found{}
	for owner, l := range there {
		if l.state != "running" {
			continue
		}
		var is found
		is.account, err = m.marked(ctx, owner)
		is.account, is.own = strings.CutSuffix(is.account, ownMark)
		if err == nil && is.account != "" {
			is.chats, err = m.inside(ctx, owner)
		}
		// Definite: its mark and chats read, an empty mark (half made), or docker saying it is not
		// there or not running. Anything else (ssh refused, a timeout, the machine away) is unknown,
		// and an unknown devpod is never taken for a stray: nothing is adopted, the next sync asks again.
		if err != nil && !noPod(err) {
			return fmt.Errorf("devpod of %s does not answer: %w", owner, err)
		}
		if err == nil && is.account != "" { // else half made, or broken: sync removes it, and it is gone
			on[owner] = is
		}
	}
	var linked []*pod
	m.mu.Lock()
	if m.adopted {
		m.mu.Unlock()
		return nil
	}
	m.adopted = true
	for owner, is := range on {
		p := m.pods[owner]
		if p == nil {
			p = &pod{owner: owner, chats: map[string]*room{}}
			m.pods[owner] = p
		}
		p.account, p.state = is.account, devpods.Running
		p.hasOwn = is.own || OwnerOf(is.account) != ""
		p.since, p.last = time.Now(), time.Now()
		for _, r := range is.chats {
			p.user = max(p.user, r.user)
			if r.chat == "" { // it ended
				continue
			}
			if was := p.chats[r.chat]; was != nil {
				r.backup = was.backup
				r.ready = r.ready && r.backup == ""
			}
			p.chats[r.chat] = r // one that is not whole is cleared and laid out anew
		}
		linked = append(linked, p)
	}
	m.mu.Unlock()
	// Known now: the starts that wait go on, and one devpod's docker that does not answer holds none of them.
	m.adopting.Unlock()
	held = false
	for _, p := range linked {
		m.link(ctx, p)
		lctx, cancel := context.WithTimeout(ctx, adoptLoginMost)
		err := m.login(lctx, p.owner, on[p.owner].account)
		cancel()
		if err != nil {
			m.Log("devpod of %s: the login of %s: %v", p.owner, on[p.owner].account, err)
		}
	}
	m.Changed()
	return nil
}

// sync holds what is known against what the machine runs.
func (m *Manager) sync(ctx context.Context) {
	if m.adopt(ctx) != nil {
		return // it is away: nothing is known to be gone
	}
	began := time.Now()
	var size []string
	if m.DiskGB > 0 {
		size = []string{"--size"}
	}
	there, err := m.list(ctx, size...)
	if err != nil {
		return
	}
	m.mu.Lock()
	var stray, gone []string
	for owner := range there {
		if m.pods[owner] == nil {
			stray = append(stray, owner)
		}
	}
	for owner, p := range m.pods {
		if !p.still() || p.state != devpods.Running {
			continue
		}
		l, ok := there[owner]
		if l.size > float64(m.DiskGB) {
			m.Log("devpod of %s: it has %.1f GB on disk, of at most %d: it is destroyed", owner, l.size, m.DiskGB)
			for chat := range p.chats {
				m.why[chat] = fmt.Sprintf("its devpod had more than %d GB on disk", m.DiskGB)
			}
			m.finish(ctx, p, began)
		} else if !ok && p.since.Before(began) {
			m.Log("devpod of %s: it is not there any more", owner)
			gone = append(gone, p.one())
			m.forget(p, true)
		}
	}
	m.mu.Unlock()
	for _, chat := range gone {
		m.wipe(chat)
	}
	for _, owner := range stray {
		if err := m.remove(ctx, owner); err != nil {
			m.Log("devpod of %s: nobody asked for it, and it could not be removed: %v", owner, err)
		}
	}
	m.Changed()
}

func (m *Manager) remove(ctx context.Context, owner string) error {
	if _, err := m.docker(ctx, nil, "rm", "-f", "-v", name(owner)); err != nil && !noPod(err) && !strings.Contains(err.Error(), "already in progress") {
		return err
	}
	return nil
}

// one is any of the chats that are or were in a devpod, "" for none. m.mu is held.
func (p *pod) one() string {
	for chat, r := range p.chats {
		if r.user != 0 {
			return chat
		}
	}
	return p.left
}

// wipe takes back all that a person handed over, by any of their chats.
func (m *Manager) wipe(chat string) {
	if chat != "" {
		m.Broker.Wipe(chat)
	}
}

// destroy ends a devpod with all that is in it. What fails is tried again by
// step, whoever writes meanwhile: they wait for the next devpod.
func (m *Manager) destroy(ctx context.Context, p *pod) error {
	m.mu.Lock()
	p.ending = true
	chat := p.one()
	m.mu.Unlock()
	m.wipe(chat)
	m.mu.Lock()
	if p.stop != nil {
		p.stop() // what still runs in it can ask for nothing after the wipe
	}
	m.mu.Unlock()
	if err := m.remove(ctx, p.owner); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forget(p, true)
	return nil
}

// Forget is an ended chat's: nothing of it is kept.
func (m *Manager) Forget(chat string) {
	m.mu.Lock()
	m.init()
	delete(m.why, chat)
	m.mu.Unlock()
	m.Broker.End(chat)
}

// Limited keeps a chat's account from devpods for a while: the next turn in its devpod has another's login.
func (m *Manager) Limited(chat string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, _ := m.room(chat); p != nil && p.account != "" {
		wait := limitWait
		if OwnerOf(p.account) != "" {
			wait = ownWait
		}
		m.limited[p.account] = now.Add(wait)
	}
}

func (m *Manager) use() map[string]*float64 {
	if m.Use == nil {
		return nil
	}
	return m.Use()
}

// List is what an operator sees.
func (m *Manager) List() devpods.List {
	use := m.use()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := devpods.List{Devpods: []devpods.Devpod{}, Waiting: len(m.waiting())}
	for _, p := range m.pods {
		if p.state != "" {
			out.Devpods = append(out.Devpods, devpods.Devpod{Owner: p.owner, Chats: len(p.chats), State: p.state, Account: p.account, Use: use[p.account], Since: cmp.Or(p.since, p.asked), Last: cmp.Or(p.last, p.asked)})
		}
	}
	slices.SortFunc(out.Devpods, func(a, b devpods.Devpod) int { return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Owner, b.Owner)) })
	return out
}
