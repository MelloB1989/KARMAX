package agent

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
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

// takeLease takes or renews this process's hold on the lanes. Only a hold
// somebody else has is refused: a database that will not say is no reason to
// leave people without an answer.
func (l *lanes) takeLease() (held bool, by store.LaneLease) {
	now, dead := l.clock.Now(), ""
	if cur, ok, err := l.st.LaneLeaseOf(l.a.def.ID); err == nil && ok && l.holder.gone(cur) {
		dead = cur.Owner
	}
	held, by, err := l.st.TakeLaneLease(store.LaneLease{AgentID: l.a.def.ID, Owner: l.owner, Process: l.holder.process,
		Host: l.holder.host, PID: l.holder.pid, Until: now.Add(laneLease)}, now, dead)
	if err != nil {
		l.log.Warn("could not see whether another process works these lanes; going on", zap.Error(err))
		held = true
	}
	return held, by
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
	if l.leased = held; held {
		l.renewStop = l.clock.AfterFunc(laneLeaseRenew, l.renew)
		return
	}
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
