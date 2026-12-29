package devpods

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
)

var (
	//go:embed scripts/prepare.sh
	prepareScript string
	//go:embed scripts/start.sh
	startScript string
	//go:embed scripts/look.sh
	lookScript string
	//go:embed scripts/tail.sh
	tailScript string
	//go:embed scripts/stop.sh
	stopScript string
	//go:embed scripts/export.sh
	exportScript string
	//go:embed scripts/import.sh
	importScript string
)

const (
	turnSeconds = "7200"
	lookSeconds = "10"
	maxAnswer   = 1 << 20
)

// The manager is the agentchat.Host of every chat in a devpod: which one is
// meant is said by the chat.
var _ agentchat.Host = (*Manager)(nil)

// Prepare lays out a chat's brief. The user id is of no use here: a devpod has one chat.
func (m *Manager) Prepare(ctx context.Context, chat string, _ int, files io.Reader) error {
	_, err := m.in(ctx, files, chat, prepareScript)
	return err
}

func (m *Manager) Start(ctx context.Context, t agentchat.Turn) error {
	tools := cmp.Or(strings.Join(t.Tools, ","), "default")
	_, err := m.in(ctx, strings.NewReader(t.Prompt), t.Chat, startScript, t.ID, t.Session, t.Prev, t.Model, tools,
		turnSeconds, strconv.Itoa(len(t.Prompt)), t.Files, t.Effort)
	if e := (interface{ ExitCode() int })(nil); errors.As(err, &e) {
		switch e.ExitCode() {
		case 43:
			return agentchat.ErrUnready
		case 44:
			return errors.Join(agentchat.ErrUnready, agentchat.ErrNoSession)
		}
	}
	return err
}

// Look says of a devpod that is gone that its turn died: the machine answered, so it is no wait.
func (m *Manager) Look(ctx context.Context, chat, turn string) (agentchat.Seen, error) {
	b, err := m.in(ctx, nil, chat, lookScript, turn, strconv.Itoa(maxAnswer), lookSeconds)
	if noPod(err) {
		m.lost(chat)
		return agentchat.Seen{State: "died", Err: "its devpod is gone"}, nil
	}
	if err != nil {
		return agentchat.Seen{}, err
	}
	s, err := agentchat.ParseSeen(b)
	if s.Limit {
		m.Limited(chat, time.Now())
	}
	return s, err
}

// lost forgets a devpod that docker does not have.
func (m *Manager) lost(chat string) {
	m.mu.Lock()
	p := m.pods[chat]
	gone := p != nil && !p.busy
	if gone {
		m.forget(p)
	}
	m.mu.Unlock()
	if gone {
		m.Broker.Wipe(chat)
	}
}

// Tail is agentchat.Tailer's: what a turn writes, masked in the devpod.
func (m *Manager) Tail(ctx context.Context, chat, turn string, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stay, leave := io.Pipe()
	defer leave.Close()
	defer context.AfterFunc(ctx, func() { leave.Close() })()
	// The reader's first lines are keys to look for, up to an empty one: here there are none.
	if _, err := w.Write([]byte("\n")); err != nil {
		return err
	}
	res, err := m.Docker.Stream(ctx, append(slices.Clone(m.Exec), inArgv(chat, tailScript, turn)...), stay, w)
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("following a turn ended with %d: %.200s", res.Exit, res.Stderr)
	}
	return err
}

const wroteScript = `cd /home/dev/.devpod/turns && [ -e "$1.started" ] || exit 1
devpod-link mask --stream-json < "$1.out"; r=$?
[ $r = 0 ] || [ $r = 3 ] || exit 1
`

// Wrote is all that a turn wrote until now, as Tail gives it, without waiting for more.
func (m *Manager) Wrote(ctx context.Context, chat, turn string, w io.Writer) error {
	if _, err := w.Write([]byte("\n")); err != nil {
		return err
	}
	res, err := m.Docker.Stream(ctx, append(slices.Clone(m.Exec), inArgv(chat, wroteScript, turn)...), bytes.NewReader(nil), w)
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("reading a turn ended with %d: %.200s", res.Exit, res.Stderr)
	}
	return err
}

// Stop ends a turn: what it said until then is there.
func (m *Manager) Stop(ctx context.Context, chat, turn string) error {
	_, err := m.in(ctx, nil, chat, stopScript, turn)
	return err
}

// Has says a chat has a devpod, or waits for one.
func (m *Manager) Has(chat string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pods[chat] != nil
}

// End destroys the chat's devpod.
func (m *Manager) End(ctx context.Context, chat string) error {
	m.mu.Lock()
	m.init()
	p := m.pods[chat]
	if p != nil && p.busy {
		m.mu.Unlock()
		return errors.New("its devpod is being made or destroyed: later")
	}
	if p != nil {
		p.busy = true
	}
	m.mu.Unlock()
	err := m.destroy(ctx, chat)
	if p != nil {
		m.mu.Lock()
		p.busy = false
		m.mu.Unlock()
	}
	return err
}

// Export makes the backup of a chat after a turn, in the devpod: fleetd has no copy.
func (m *Manager) Export(ctx context.Context, chat, session string, most int64) (sum string, size int64, err error) {
	b, err := m.in(ctx, nil, chat, exportScript, chat, session, strconv.FormatInt(most, 10))
	if err != nil {
		return "", 0, err
	}
	sum, n, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	size, err = strconv.ParseInt(n, 10, 64)
	if err != nil || size <= 0 || size > most || len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
		return "", 0, fmt.Errorf("the devpod said no sum and size: %.80q", b)
	}
	return sum, size, nil
}

// Backup writes the backup with a sum out of the devpod, which has the last one.
func (m *Manager) Backup(ctx context.Context, chat, sum string, w io.Writer) error {
	res, err := m.Docker.Stream(ctx, append(slices.Clone(m.Exec), inArgv(chat, `exec cat "/home/dev/.devpod/backup-$1.tar.gz"`, sum)...), bytes.NewReader(nil), w)
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("the backup ended with %d: %.200s", res.Exit, res.Stderr)
	}
	return err
}
