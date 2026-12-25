package agent

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// One process works an agent's lanes.
//
// Everything lanes hold is on disk, so a second process on the same database
// would take up what the first is in the middle of, and answer it again. The
// first holds a lease, and the second stores what it is given and waits. A
// holder that is known to be dead is not waited for.

const (
	laneLease      = 45 * time.Second
	laneLeaseRenew = 15 * time.Second
)

// laneHolder is a process that may hold lanes.
type laneHolder struct {
	process, host string
	pid           int
}

var thisProcess = func() laneHolder {
	host, _ := os.Hostname()
	// A process id means something only among the processes that share it: two
	// containers may have one host name.
	if ns, err := os.Readlink("/proc/self/ns/pid"); err == nil {
		host += " " + ns
	}
	return laneHolder{process: uuid.New().String(), host: host, pid: os.Getpid()}
}()

// gone reports a holder that has certainly ended: one of this machine whose
// process is no more, or whose process id is ours by now.
func (h laneHolder) gone(held store.LaneLease) bool {
	if held.Host == "" || held.Host != h.host || held.Process == h.process || runtime.GOOS == "windows" {
		return false
	}
	if held.PID == h.pid {
		return true
	}
	p, err := os.FindProcess(held.PID)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}

// errNotHeld is a turn whose lanes another process has by now.
var errNotHeld = errors.New("another KARMAX process has taken over this work, so nothing more is done here")

// takeLease takes or renews this process's hold on the lanes. Only a hold
// somebody else has is refused: a database that will not say is no reason to
// leave people without an answer. How long a hold lasts is between processes,
// so it goes by the database's time; heldUntil is the same for this process
// alone, by a clock that setting the time does not move.
func (l *lanes) takeLease() (held bool, by store.LaneLease) {
	began, dead := l.clock.Now(), ""
	if cur, ok, err := l.st.LaneLeaseOf(l.a.def.ID); err == nil && ok && l.holder.gone(cur) {
		dead = cur.Owner
	}
	now, err := l.leaseTime()
	if err == nil {
		held, by, err = l.st.TakeLaneLease(store.LaneLease{AgentID: l.a.def.ID, Owner: l.owner, Process: l.holder.process,
			Host: l.holder.host, PID: l.holder.pid, Until: now.Add(laneLease)}, now, dead)
	}
	if err != nil {
		l.log.Warn("could not see whether another process works these lanes; going on", zap.Error(err))
		return true, by
	}
	if held {
		l.mu.Lock()
		l.heldUntil = began.Add(laneLease)
		l.mu.Unlock()
	}
	return held, by
}

// stillHeld is asked before a turn does anything that cannot be taken back.
// A process that slept, or a clock that jumped, may have let the hold run out
// under a turn, and another process then works the same events. It is one read
// of the hold; only one that ran out is also renewed.
func (l *lanes) stillHeld() error {
	l.mu.Lock()
	lost, fresh := l.lost, l.clock.Now().Before(l.heldUntil)
	l.mu.Unlock()
	if lost {
		return errNotHeld
	}
	cur, ok, err := l.st.LaneLeaseOf(l.a.def.ID)
	switch {
	case err != nil && fresh:
		return nil // nobody can have taken it yet
	case err != nil:
		return fmt.Errorf("cannot tell whether another KARMAX process has taken over this work: %w", err)
	case fresh && ok && cur.Owner == l.owner:
		return nil
	}
	if held, by := l.takeLease(); !held {
		l.loseLease(by)
		return errNotHeld
	}
	return nil
}

// mayRun is the guard of a lane turn's tools: one that only reads may always
// run, any other only while this process holds the lanes.
func (a *Agent) mayRun(t tools.Tool) error {
	l := a.laneSet()
	if l == nil || t.Manifest().ReadOnly {
		return nil
	}
	return l.stillHeld()
}

// lease has these lanes held before anything in them runs. It reports false
// while another process has them.
func (l *lanes) lease() bool {
	held, by := l.takeLease()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.leased = held && !l.closed
	switch {
	case !held && !l.refused:
		l.refused = true
		l.log.Error("another KARMAX process works on this database; waiting for it to end",
			zap.String("host", by.Host), zap.Int("pid", by.PID))
		builtin.PushAppNotificationQuiet(l.a.store, l.a.def.ID, "alert", "Two KARMAX processes on one database",
			fmt.Sprintf("Process %d on %s is already handling events. This one (process %d on %s) stores what it is given and takes over when that one ends.",
				by.PID, by.Host, l.holder.pid, l.holder.host))
	case l.leased:
		l.refused = false
		if err := l.st.CloseDeadTurnRuns(l.a.def.ID, l.owner); err != nil {
			l.log.Warn("could not end the calls of a process that has ended", zap.Error(err))
		}
		l.renewStop = l.clock.AfterFunc(laneLeaseRenew, l.renew)
	}
	return held
}

// renew keeps the hold. Lost, what these lanes have in memory is another's
// now, so the agent starts afresh and goes by what is on disk.
func (l *lanes) renew() {
	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	if closed {
		return
	}
	held, by := l.takeLease()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	if held {
		l.leased = true
		l.renewStop = l.clock.AfterFunc(laneLeaseRenew, l.renew)
		return
	}
	l.lose(by)
}

// loseLease is lose for a caller without mu.
func (l *lanes) loseLease(by store.LaneLease) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lose(by)
}

// lose stops work in lanes another process has now. Held under mu.
func (l *lanes) lose(by store.LaneLease) {
	if l.lost || l.closed {
		l.lost = true
		return
	}
	l.leased, l.lost = false, true
	l.log.Error("another KARMAX process took over this database; starting afresh", zap.String("host", by.Host), zap.Int("pid", by.PID))
	l.a.triggerCleanRestart(fmt.Errorf("process %d on %s took over the lanes", by.PID, by.Host))
}

// leave gives the hold up once the last turn is over.
func (l *lanes) leave() {
	give := func() {
		l.mu.Lock()
		had := l.leased
		l.leased = false
		l.mu.Unlock()
		if !had {
			return
		}
		if err := l.st.LeaveLaneLease(l.owner); err != nil {
			l.log.Warn("could not give up the lanes; they are free in a while", zap.Duration("in", laneLease), zap.Error(err))
		}
	}
	if l.wait(100 * time.Millisecond) {
		give()
		return
	}
	go func() { l.wg.Wait(); give() }()
}
