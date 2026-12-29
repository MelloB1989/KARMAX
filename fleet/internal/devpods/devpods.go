package devpods

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	_ "embed"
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
	devUser  = "10002:10002"

	label   = "karmax.devpod"
	network = "devpods"
	bridge  = "devpods0" // as net.nft has it

	every     = 2 * time.Second
	syncEvery = 30 * time.Second
	wakeMost  = 10 * time.Minute // a machine that does not answer for so long is a failed start
	makeTries = 3
	// limitWait is how long an account that hit its limit gets no devpod's turn, as for other chats.
	limitWait = 5 * time.Minute
)

//go:embed scripts/net.nft
var netRules string

// Config is what a fleet sets (config.Devpods), with its defaults filled in.
type Config struct {
	Exec       []string // the docker CLI prefix that reaches the machine
	Image      string
	Max        int // devpods at once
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
	// Use is how much of each account's nearest limit is used, in percent; nil when nobody knows.
	Use func() map[string]*float64
	// Live says a chat may have a devpod: one that has none is destroyed.
	Live func(chat string) bool
	// Changed says that a chat's devpod is in another state.
	Changed func()
	Broker  *access.Broker
	Log     func(format string, args ...any)

	mu      sync.Mutex
	pods    map[string]*pod
	limited map[string]time.Time // account → no turn before
	why     map[string]string    // chat → why its last devpod did not start
	find    bool                 // somebody waits to know which run
	adopted bool                 // those that ran before fleetd started are known
	synced  time.Time
	hub     hub
	noQuota atomic.Bool
	wg      sync.WaitGroup
}

type pod struct {
	chat, owner string
	account     string // "" waits for one
	state       string
	asked       time.Time // since when it waits, or was asked for
	since, last time.Time
	backup      string // a file to begin from, removed once it is laid out
	next        time.Time
	tries       int
	busy        bool // it is made, given another login or destroyed now
	stop        context.CancelFunc
}

func name(chat string) string { return "devpod-" + chat }

// docker runs one command of docker on the machine.
func (m *Manager) docker(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	return m.Docker.Run(ctx, append(slices.Clone(m.Exec), args...), stdin)
}

// in runs a script in a devpod as devUser.
func (m *Manager) in(ctx context.Context, stdin io.Reader, chat, script string, args ...string) ([]byte, error) {
	return m.docker(ctx, stdin, inArgv(chat, script, args...)...)
}

func inArgv(chat, script string, args ...string) []string {
	return append([]string{"exec", "-i", "-u", devUser, "-e", "HOME=/home/dev", "-w", "/home/dev", name(chat), "bash", "-c", script, "devpod"}, args...)
}

// noPod says that an error of docker's is a container that is not there, not a machine that does not answer.
func noPod(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "No such container") || strings.Contains(err.Error(), "is not running"))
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

// Need asks for a chat's devpod, and says whether it can take a turn now.
// Those that wait get theirs in the order they asked in.
func (m *Manager) Need(chat, owner string, now time.Time) (ready bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	p := m.pods[chat]
	if p == nil {
		m.pods[chat] = &pod{chat: chat, owner: owner, asked: now}
		return false
	}
	if p.state != devpods.Running || p.busy || p.account == "" { // without an account it waits for another's login
		return false
	}
	if m.limited[p.account].After(now) { // another account's login for this turn
		p.account, p.asked = "", now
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

// ErrThere is a backup for a chat that has a devpod.
var ErrThere = errors.New("this chat has a devpod: a backup is taken when it is gone")

// Restore asks for a new devpod made from a backup's file, which is the
// manager's from then on when there is no error.
func (m *Manager) Restore(chat, owner, file string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	if p := m.pods[chat]; p != nil && (p.state != "" || p.busy || p.backup != "") {
		return ErrThere
	}
	m.pods[chat] = &pod{chat: chat, owner: owner, asked: now, backup: file}
	return nil
}

// State is a chat's devpod's: "" when there is none, and known is false while
// that cannot be said, because the machine has not answered since fleetd started.
func (m *Manager) State(chat string) (state string, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pods[chat]
	switch {
	case p == nil:
		return "", m.adopted
	case p.state == "" && (p.account != "" || p.backup != ""):
		return devpods.Starting, true
	}
	return p.state, true
}

// Place is a chat's place among those that wait for a devpod or an account, 0
// when it does not; why is what kept its last start from working.
func (m *Manager) Place(chat string) (place int, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	why = m.why[chat]
	for i, p := range m.waiting() {
		if p.chat == chat {
			return i + 1, why
		}
	}
	return 0, why
}

func (m *Manager) waiting() (out []*pod) {
	for _, p := range m.pods {
		if p.account == "" {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b *pod) int { return cmp.Or(a.asked.Compare(b.asked), cmp.Compare(a.chat, b.chat)) })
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
	chats := slices.Collect(maps.Keys(m.pods))
	m.mu.Unlock()
	dead := map[string]bool{}
	for _, chat := range chats { // asked without the lock: who answers has one of their own
		dead[chat] = !m.Live(chat)
	}
	if waits {
		rooms = accounts.Only(m.Rooms(), m.Accounts)
	}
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
	open, made := map[string]int{}, 0
	for chat, p := range m.pods {
		if !p.busy && dead[chat] {
			if p.state == "" { // nothing was made for it
				m.forget(p)
			} else if !now.Before(p.next) {
				p.next = now.Add(syncEvery) // when its machine does not answer
				m.do(p, func() { _ = m.destroy(ctx, chat) })
			}
			continue // what is on its way out keeps nobody waiting
		}
		if p.account != "" {
			open[p.account]++
		}
		if p.account != "" || p.state == devpods.Running {
			made++
		}
	}
	for _, p := range m.waiting() {
		if p.busy || p.state == "" && made >= m.Max {
			continue
		}
		account, _ := accounts.Pick(rooms, open, m.PerAccount)
		if account == "" {
			break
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
		if p.state == devpods.Starting && !p.busy && !now.Before(p.next) {
			m.do(p, func() { m.start(ctx, p) })
		}
	}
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

// forget drops what is known of a devpod that is not there. m.mu is held.
func (m *Manager) forget(p *pod) {
	if p.stop != nil {
		p.stop()
	}
	if p.backup != "" {
		os.Remove(p.backup)
	}
	if m.pods[p.chat] == p {
		delete(m.pods, p.chat)
	}
}

// start makes a devpod; one that does not start is tried again, then given up.
func (m *Manager) start(ctx context.Context, p *pod) {
	err := m.make(ctx, p)
	if ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pods[p.chat] != p { // destroyed meanwhile
		return
	}
	if err == nil {
		delete(m.why, p.chat)
		p.state, p.tries = devpods.Running, 0
		p.since, p.last = time.Now(), time.Now()
		return
	}
	m.Log("devpod of chat %s on %s: it did not start: %v", p.chat, p.account, err)
	p.tries++
	p.next = time.Now().Add(time.Duration(p.tries) * 10 * time.Second)
	if p.tries >= makeTries {
		m.why[p.chat] = "its devpod did not start"
		m.forget(p)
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
	if err := m.adopt(ctx, p); err != nil {
		return err
	}
	m.mu.Lock()
	ran, backup := !p.since.IsZero(), p.backup
	m.mu.Unlock()
	if ran { // it ran all along: fleetd was started anew
		return nil
	}
	defer func() {
		if err != nil {
			gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if rerr := m.remove(gctx, p.chat); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
	}()
	if err := m.guard(ctx); err != nil {
		return fmt.Errorf("its network is not guarded, so it is not started: %w", err)
	}
	if err := m.remove(ctx, p.chat); err != nil { // what an earlier try left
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
	if err := m.login(ctx, p.chat, p.account); err != nil {
		return err
	}
	m.link(ctx, p)
	if backup != "" {
		f, err := os.Open(backup)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := m.in(ctx, f, p.chat, importScript); err != nil {
			return fmt.Errorf("its backup: %w", err)
		}
	}
	if err := m.mark(ctx, p.chat, p.account); err != nil {
		return err
	}
	if backup != "" { // only now: another try needs it
		os.Remove(backup)
		m.mu.Lock()
		p.backup = ""
		m.mu.Unlock()
	}
	return nil
}

// mark says in a devpod which account it is on. It is the last step of making
// one: adopt takes on none without it, for it may lack its login or its files.
// Only linkUser can write there.
func (m *Manager) mark(ctx context.Context, chat, account string) error {
	_, err := m.docker(ctx, nil, "exec", "-u", linkUser, name(chat), "sh", "-c",
		`printf %s "$1" > /run/devpod/account.part && mv /run/devpod/account.part /run/devpod/account`, "devpod", account)
	return err
}

// marked is the account of a devpod that is whole, "" for one that is not.
func (m *Manager) marked(ctx context.Context, chat string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, err := m.docker(ctx, nil, "exec", "-u", linkUser, name(chat), "sh", "-c", "cat /run/devpod/account 2>/dev/null || :")
	return strings.TrimSpace(string(b)), err
}

// runArgs are a devpod's limits. It has no volume, no port and no environment
// of fleetd's: all it is given comes in by its main process.
func (m *Manager) runArgs(p *pod) []string {
	n := func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
	mem := strconv.FormatInt(int64(m.MemGB*1024), 10) + "m"
	args := []string{"run", "-d", "--rm", "--init", "--name", name(p.chat), "--hostname", "devpod",
		"--label", label + "=1", "--label", label + ".chat=" + p.chat, "--label", label + ".owner=" + p.owner,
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
func (m *Manager) login(ctx context.Context, chat, account string) error {
	l := m.Login(account)
	if l == "" {
		return fmt.Errorf("%s has no login of its own to give", account)
	}
	_, err := m.docker(ctx, strings.NewReader(l), "exec", "-i", "-u", linkUser, name(chat), "devpod-link", "login", "set")
	return err
}

func (m *Manager) relogin(ctx context.Context, p *pod, account string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := m.mark(ctx, p.chat, account) // first: adopt gives a devpod the login of the account it is marked with
	if err == nil {
		err = m.login(ctx, p.chat, account)
	}
	if err == nil {
		m.Log("devpod of chat %s: it goes on with the login of %s", p.chat, account)
		return
	}
	m.Log("devpod of chat %s: the login of %s: %v", p.chat, account, err)
	m.mu.Lock()
	defer m.mu.Unlock()
	p.account = ""
	if noPod(err) {
		m.forget(p)
	}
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
		for ctx.Err() == nil {
			in, toPod := io.Pipe()
			fromPod, out := io.Pipe()
			lctx, cancel := context.WithCancel(ctx)
			go func() {
				_, err := m.Docker.Stream(lctx, append(slices.Clone(m.Exec), "exec", "-i", "-u", linkUser, name(p.chat), "devpod-link", "attach"), in, out)
				out.CloseWithError(cmp.Or(err, io.EOF))
				in.Close()
			}()
			err := m.Broker.Link(lctx, p.chat, toPod, fromPod)
			cancel()
			toPod.Close()
			fromPod.Close()
			if ctx.Err() == nil && err != nil {
				m.Log("devpod of chat %s: its link: %v", p.chat, err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

type listed struct {
	chat, owner, state string
	size               float64 // GB, when it was asked for
}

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
		l := listed{state: r.State, size: gigabytes(r.Size)}
		for kv := range strings.SplitSeq(r.Labels, ",") {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case label + ".chat":
				l.chat = v
			case label + ".owner":
				l.owner = v
			}
		}
		if l.chat != "" {
			out[l.chat] = l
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

// adopt takes on the devpods that ran before fleetd started. begun, when it is
// one that starts, may turn out to be one of them.
func (m *Manager) adopt(ctx context.Context, begun *pod) error {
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
	on := map[string]string{}
	for chat, l := range there {
		if l.state != "running" {
			continue
		}
		account, err := m.marked(ctx, chat)
		if err != nil && !noPod(err) {
			if _, lerr := m.list(ctx); lerr != nil {
				return lerr // the machine is away: nothing is known
			}
			m.Log("devpod of chat %s: nothing can be run in it: %v", chat, err)
		}
		if err == nil && account != "" {
			on[chat] = account
		}
	}
	var linked []*pod
	m.mu.Lock()
	if m.adopted {
		m.mu.Unlock()
		return nil
	}
	m.adopted = true
	for chat, l := range there {
		if on[chat] == "" { // half made, or broken: sync removes it, and its chat's devpod is gone
			continue
		}
		p := m.pods[chat]
		if p != nil && (p.backup != "" || p.busy && p != begun) {
			continue // it is made anew
		}
		if p == nil {
			p = &pod{chat: chat}
			m.pods[chat] = p
		}
		p.owner, p.account, p.state = l.owner, on[chat], devpods.Running
		p.since, p.last = time.Now(), time.Now()
		linked = append(linked, p)
	}
	m.mu.Unlock()
	for _, p := range linked {
		m.link(ctx, p)
		if err := m.login(ctx, p.chat, on[p.chat]); err != nil {
			m.Log("devpod of chat %s: the login of %s: %v", p.chat, on[p.chat], err)
		}
	}
	m.Changed()
	return nil
}

// sync holds what is known against what the machine runs.
func (m *Manager) sync(ctx context.Context) {
	if m.adopt(ctx, nil) != nil {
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
	for chat := range there {
		if m.pods[chat] == nil {
			stray = append(stray, chat)
		}
	}
	for chat, p := range m.pods {
		if l := there[chat]; l.size > float64(m.DiskGB) && !p.busy {
			m.Log("devpod of chat %s: it has %.1f GB on disk, of at most %d: it is destroyed", chat, l.size, m.DiskGB)
			m.why[chat] = fmt.Sprintf("its devpod had more than %d GB on disk", m.DiskGB)
			m.do(p, func() { _ = m.destroy(ctx, chat) })
			continue
		}
		if _, ok := there[chat]; !ok && !p.busy && p.state == devpods.Running && p.since.Before(began) {
			m.Log("devpod of chat %s: it is not there any more", chat)
			gone = append(gone, chat)
			m.forget(p)
		}
	}
	m.mu.Unlock()
	for _, chat := range gone {
		m.Broker.Wipe(chat)
	}
	for _, chat := range stray {
		if err := m.remove(ctx, chat); err != nil {
			m.Log("devpod of chat %s: it is nobody's, and could not be removed: %v", chat, err)
		}
	}
	m.Changed()
}

func (m *Manager) remove(ctx context.Context, chat string) error {
	if _, err := m.docker(ctx, nil, "rm", "-f", "-v", name(chat)); err != nil && !noPod(err) && !strings.Contains(err.Error(), "already in progress") {
		return err
	}
	return nil
}

// destroy ends a devpod with all that is in it.
func (m *Manager) destroy(ctx context.Context, chat string) error {
	m.Broker.Wipe(chat)
	if err := m.remove(ctx, chat); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.pods[chat]; p != nil {
		m.forget(p)
	}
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

// Limited keeps a chat's account from devpods for a while: its next turn has another's login.
func (m *Manager) Limited(chat string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.pods[chat]; p != nil && p.account != "" {
		m.limited[p.account] = now.Add(limitWait)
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
			out.Devpods = append(out.Devpods, devpods.Devpod{Chat: p.chat, Owner: p.owner, State: p.state, Account: p.account, Use: use[p.account], Since: cmp.Or(p.since, p.asked), Last: cmp.Or(p.last, p.asked)})
		}
	}
	slices.SortFunc(out.Devpods, func(a, b devpods.Devpod) int { return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Chat, b.Chat)) })
	return out
}
