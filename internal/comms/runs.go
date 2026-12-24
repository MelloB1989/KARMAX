package comms

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// A claim in the send ledger belongs to one run of a process. While the run
// lives its claims are its own business; when it is gone, a claim it left
// before the provider was called is free at once, and one it left while the
// provider was being called is an unknown outcome.

// runsGroup holds one entry per live run, renewed while it runs.
const runsGroup = "comms.runs"

// runBeat is how often a run renews its entry; runLapse is how long the
// entry lives unrenewed: three beats, a margin for a slow store or a clock
// that moves. sweepEvery is how often the ledger is swept for unknown
// outcomes to tell the operator of. A run reads them once, when it starts.
var (
	runBeat    = 20 * time.Second
	runLapse   = 3 * runBeat
	sweepEvery = 5 * time.Minute
)

// runInfo is what a run's entry says of it. A PID names one process only on
// one kernel boot and in one PID namespace, and only while the process that
// has it started when the run's did: two containers may share a host name
// and a PID, and a PID is reused.
type runInfo struct {
	Host  string
	PID   int
	Boot  string `json:",omitempty"` // the kernel's boot id
	NS    string `json:",omitempty"` // the PID namespace
	Start string `json:",omitempty"` // when the process started, in the kernel's ticks since boot
}

// run is this process's run of the manager.
type run struct {
	once  sync.Once
	id    string
	host  string
	lapse time.Duration
	me    runInfo
}

// localRuns are the runs of managers in this process, which this process
// knows to be alive.
var localRuns sync.Map

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// runID is the manager's run, started on first use (StartAll uses it): its
// entry is written and renewed, and the ledger swept, until the process ends.
func (m *Manager) runID() string {
	m.run.once.Do(func() {
		m.run.id = newID()
		m.run.host, _ = os.Hostname()
		m.run.lapse = runLapse
		m.run.me = thisProcess()
		m.run.me.Host = m.run.host
		localRuns.Store(m.run.id, true)
		m.beat()
		beat, sweep := time.NewTicker(runBeat), time.NewTicker(sweepEvery)
		go func() {
			for {
				select {
				case <-beat.C:
					m.beat()
				case <-sweep.C:
					m.SweepUnknown()
				}
			}
		}()
	})
	return m.run.id
}

func (m *Manager) beat() {
	raw, _ := json.Marshal(m.run.me)
	if err := m.store.KVSet(runsGroup, m.run.id, string(raw), m.run.lapse); err != nil {
		m.log.Warn("could not renew this run's entry in the send ledger", zap.Error(err))
	}
}

// runAlive reports whether the run that owns a claim is still running: its
// entry is renewed and, when the entry names a process this host can see for
// certain, that process still runs. An entry that cannot be read counts as
// alive: a live run's claim is never taken on a guess.
func (m *Manager) runAlive(id string) bool {
	if id == "" {
		return false
	}
	if id == m.runID() {
		return true
	}
	raw, found, err := m.store.KVGet(runsGroup, id)
	if err != nil {
		return true
	}
	if !found {
		return false
	}
	var r runInfo
	if json.Unmarshal([]byte(raw), &r) != nil {
		return true
	}
	me := m.run.me
	if r.PID <= 0 || r.Boot == "" || r.NS == "" || r.Boot != me.Boot || r.NS != me.NS {
		return true // another boot or namespace, or unknown: only the entry decides
	}
	if r.PID == me.PID {
		_, ours := localRuns.Load(id)
		return ours // this process: its runs are known here
	}
	start, ok := processStart(r.PID)
	if !ok {
		return false // a restart: the old process is gone
	}
	return r.Start == "" || start == r.Start // else its PID was reused
}

// thisProcess is what names this process to other runs on this host.
func thisProcess() runInfo {
	r := runInfo{PID: os.Getpid()}
	if b, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		r.Boot = strings.TrimSpace(string(b))
	}
	if ns, err := os.Readlink("/proc/self/ns/pid"); err == nil {
		r.NS = ns
	}
	r.Start, _ = processStart(r.PID)
	return r
}

// processStart is when a process started, from /proc; false when there is
// no such process here.
func processStart(pid int) (string, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	// The command name, in parentheses, may hold spaces; the fields after
	// it are plain. starttime is the 22nd field, the 20th after the name.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", true
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return "", true
	}
	return f[19], true
}
